// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package bifrost

import (
	"bytes"
	"encoding/base64"
	"image"
	"slices"

	// Register standard image decoders for image.DecodeConfig.
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"

	"github.com/maximhq/bifrost/core/schemas"

	// Register the WebP decoder for image.DecodeConfig.
	_ "golang.org/x/image/webp"

	"github.com/mattermost/mattermost-plugin-agents/v2/format"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
)

const mib = 1024 * 1024

// Documented hard-reject pixel, per-image byte, and request-wide image limits
// for vision input. Bifrost's model catalog ships token limits and
// image-generation pricing tiers, not input-image caps, so these live here.
//
// These are rejection ceilings, not the sizes the model actually processes.
// Where a provider has no documented hard reject limit for a dimension, byte
// size, or count, the corresponding field is 0 (no omission).
const (
	// https://platform.claude.com/docs/en/build-with-claude/vision
	// https://platform.claude.com/docs/en/api/overview
	// Per-image limit: 10 MB (10,485,760 base64 bytes) on first-party Anthropic
	// API and Claude on Google Cloud; 5 MB (5,242,880 base64 bytes) on Bedrock.
	// Image count: 100 for 200k-context models (600 for 1M-context models); we
	// cap at 100 so every Claude model accepts the request.
	// Total request payload: 128 MB on first-party Anthropic API, 32 MB on
	// Microsoft Foundry (Azure), and 30 MB on Google-managed Vertex AI.
	// Budgets are sized in MiB to leave >4 MB of headroom for conversation
	// text, tools, and JSON even under decimal MB enforcement.
	anthropicMaxImageDimension          = 8000
	anthropicManyImageDimension         = 2000
	anthropicManyImageThreshold         = 20
	anthropicMaxImageBase64Bytes        = 10 * mib
	anthropicMaxRequestImages           = 100
	anthropicMaxRequestImageBytes       = 100 * mib
	anthropicAzureMaxRequestImageBytes  = 26 * mib // under 32 MB (32,000,000 B) Microsoft Foundry limit
	anthropicVertexMaxRequestImageBytes = 24 * mib // under 30 MB (30,000,000 B) Vertex Google-managed limit

	// https://docs.aws.amazon.com/bedrock/latest/APIReference/API_runtime_Message.html
	// https://platform.claude.com/docs/en/build-with-claude/vision
	// https://platform.claude.com/docs/en/api/overview
	// https://platform.claude.com/docs/en/build-with-claude/claude-on-amazon-bedrock-legacy
	// Converse API caps each image at 3.75 MiB raw (== 5 MiB base64-encoded),
	// 8000x8000 px, and 20 images per message. Anthropic documents a 20 MB
	// request payload ceiling on Bedrock (bedrock-runtime); 15 MiB
	// (15,728,640 B) leaves >4.2 MB of headroom under a decimal 20 MB cap for
	// conversation text, tools, and JSON.
	bedrockMaxImageBase64Bytes  = 5 * mib
	bedrockMaxRequestImages     = 20
	bedrockMaxRequestImageBytes = 15 * mib

	// https://developers.openai.com/api/docs/guides/images-vision
	// Newest models scale any longer side down to 65535 before the separate
	// 30k-patch reject. OpenAI documents up to 1,500 images and 512 MB total
	// payload per request (reserve 32 MiB for text/tools), with no separate
	// per-image byte reject.
	openaiMaxImageDimension    = 65535
	openaiMaxRequestImages     = 1500
	openaiMaxRequestImageBytes = 480 * mib

	// https://learn.microsoft.com/en-us/azure/foundry/openai/how-to/gpt-with-vision
	// Azure OpenAI limits input images to 20 MB each (enforced on base64 bytes
	// to stay safely under either raw or encoded checks) and 10 images per chat
	// request.
	azureMaxImageBase64Bytes = 20 * mib
	azureMaxRequestImages    = 10

	// https://ai.google.dev/gemini-api/docs/image-understanding
	// Gemini Developer API caps inline requests at 20 MB total (including
	// prompts; reserve 4 MiB for text/tools) and up to 3,600 images per request.
	geminiMaxRequestImages     = 3600
	geminiMaxRequestImageBytes = 16 * mib

	// https://docs.cloud.google.com/gemini-enterprise-agent-platform/reference/models/inference
	// https://docs.cloud.google.com/gemini/platform/models/capabilities/image-understanding
	// Vertex AI Gemini accepts up to 3,000 images per request, 30 MiB per inline
	// image on non-migrated Gemini 2.5 endpoints (256 MB on standard Gemini 3+),
	// and 500 MiB total payload (reserve 20 MiB for text/tools).
	vertexMaxImageBase64Bytes  = 30 * mib
	vertexMaxRequestImages     = 3000
	vertexMaxRequestImageBytes = 480 * mib

	// https://docs.cohere.com/docs/image-inputs
	// Cohere allows up to 20 images per request or 20 MB total data, whichever
	// comes first (16 MiB leaves >3.2 MB headroom under a decimal 20 MB cap).
	cohereMaxRequestImages     = 20
	cohereMaxRequestImageBytes = 16 * mib

	// https://docs.mistral.ai/resources/known-limitations
	// Mistral enforces 20 MB per image; image count depends on model and token
	// budget (no fixed count or total byte reject).
	mistralMaxImageBase64Bytes = 20 * mib
)

// imageLimits captures all per-image and request-wide vision limits for a
// single provider hop. A zero field disables that check.
type imageLimits struct {
	maxDimension        int
	manyImageDimension  int
	manyImageThreshold  int
	maxImageBase64Bytes int
	maxRequestImages    int
	maxRequestBytes     int
}

// effectiveMaxImageBase64Bytes returns the strictest byte ceiling a single
// image can ever satisfy for this hop. When a provider documents only a total
// request size (e.g. Gemini's 20 MB inline limit), a single image exceeding
// that ceiling can never fit and is omitted per-image so it does not evict
// valid history images.
func (l imageLimits) effectiveMaxImageBase64Bytes() int {
	switch {
	case l.maxImageBase64Bytes > 0 && l.maxRequestBytes > 0:
		return min(l.maxImageBase64Bytes, l.maxRequestBytes)
	case l.maxImageBase64Bytes > 0:
		return l.maxImageBase64Bytes
	default:
		return l.maxRequestBytes
	}
}

// imageLimitsFor returns the vision limits for one hop given its base provider
// and the messages-API provider resolved for the target model (e.g. Claude on
// Vertex or Azure uses Anthropic's Messages API).
func imageLimitsFor(base, messagesAPI schemas.ModelProvider) imageLimits {
	switch base {
	case schemas.Anthropic:
		return imageLimits{
			maxDimension:        anthropicMaxImageDimension,
			manyImageDimension:  anthropicManyImageDimension,
			manyImageThreshold:  anthropicManyImageThreshold,
			maxImageBase64Bytes: anthropicMaxImageBase64Bytes,
			maxRequestImages:    anthropicMaxRequestImages,
			maxRequestBytes:     anthropicMaxRequestImageBytes,
		}
	case schemas.Bedrock, schemas.BedrockMantle:
		return imageLimits{
			maxDimension:        anthropicMaxImageDimension,
			manyImageDimension:  anthropicManyImageDimension,
			manyImageThreshold:  anthropicManyImageThreshold,
			maxImageBase64Bytes: bedrockMaxImageBase64Bytes,
			maxRequestImages:    bedrockMaxRequestImages,
			maxRequestBytes:     bedrockMaxRequestImageBytes,
		}
	case schemas.OpenAI:
		return imageLimits{
			maxDimension:     openaiMaxImageDimension,
			maxRequestImages: openaiMaxRequestImages,
			maxRequestBytes:  openaiMaxRequestImageBytes,
		}
	case schemas.Azure:
		if messagesAPI == schemas.Anthropic {
			return imageLimits{
				maxDimension:        anthropicMaxImageDimension,
				manyImageDimension:  anthropicManyImageDimension,
				manyImageThreshold:  anthropicManyImageThreshold,
				maxImageBase64Bytes: anthropicMaxImageBase64Bytes,
				maxRequestImages:    anthropicMaxRequestImages,
				maxRequestBytes:     anthropicAzureMaxRequestImageBytes,
			}
		}
		return imageLimits{
			maxDimension:        openaiMaxImageDimension,
			maxImageBase64Bytes: azureMaxImageBase64Bytes,
			maxRequestImages:    azureMaxRequestImages,
		}
	case schemas.Gemini:
		return imageLimits{
			maxRequestImages: geminiMaxRequestImages,
			maxRequestBytes:  geminiMaxRequestImageBytes,
		}
	case schemas.Vertex:
		if messagesAPI == schemas.Anthropic {
			return imageLimits{
				maxDimension:        anthropicMaxImageDimension,
				manyImageDimension:  anthropicManyImageDimension,
				manyImageThreshold:  anthropicManyImageThreshold,
				maxImageBase64Bytes: anthropicMaxImageBase64Bytes,
				maxRequestImages:    anthropicMaxRequestImages,
				maxRequestBytes:     anthropicVertexMaxRequestImageBytes,
			}
		}
		return imageLimits{
			maxImageBase64Bytes: vertexMaxImageBase64Bytes,
			maxRequestImages:    vertexMaxRequestImages,
			maxRequestBytes:     vertexMaxRequestImageBytes,
		}
	case schemas.Cohere:
		return imageLimits{
			maxRequestImages: cohereMaxRequestImages,
			maxRequestBytes:  cohereMaxRequestImageBytes,
		}
	case schemas.Mistral:
		return imageLimits{
			maxImageBase64Bytes: mistralMaxImageBase64Bytes,
		}
	default:
		return imageLimits{}
	}
}

// maxImageDimension is the per-side pixel limit above which we omit an image
// rather than send it to the base provider type. Zero means the provider has no
// documented pixel reject and we do not omit on dimensions.
func maxImageDimension(provider schemas.ModelProvider, imageCount int) int {
	limits := imageLimitsFor(provider, provider)
	if limits.manyImageThreshold > 0 && imageCount > limits.manyImageThreshold {
		return limits.manyImageDimension
	}
	return limits.maxDimension
}

// countRequestImages counts files that may be sent as images. It filters on the
// declared type rather than the sniffed one: only files declared as supported
// images carry bytes, so this never undercounts, and sniffing can only turn
// one of them into a placeholder. Overcounting at worst applies the stricter
// many-image limit, and counting here never reads (and so never drains) a
// file's Reader before multimodalContent does.
func countRequestImages(posts []llm.Post) int {
	n := 0
	for _, post := range posts {
		for _, file := range post.Files {
			if llm.IsSupportedImageMimeType(file.MimeType) {
				n++
			}
		}
	}
	return n
}

// preparedImage is the resolved rendering decision for one llm.File in a hop:
// either inline image bytes (placeholder == "") or a formatted placeholder text
// block (placeholder != "").
type preparedImage struct {
	mimeType    string
	data        []byte
	placeholder string
}

type imageCandidate struct {
	postIdx      int
	fileIdx      int
	sentWidth    int
	sentHeight   int
	encodedBytes int
	meta         format.OmittedImage
}

// prepareRequestImages evaluates every user-post image across posts against a
// single hop's imageLimits in three passes:
//  1. Per-image checks: supported MIME (declared and sniffed), readable bytes,
//     normal pixel dimension cap, and effective per-image base64 byte cap.
//  2. Request-wide image budget: applied only when the surviving images exceed
//     maxRequestImages or maxRequestBytes. Images in the current turn (the last
//     user post) are prioritized ahead of history images.
//  3. Many-image dimension tightening: if the surviving inline count still
//     exceeds manyImageThreshold (e.g. >20 on Anthropic), omit any image whose
//     sent dimensions exceed manyImageDimension.
//
// Cache-prefix stability (Pass 2):
// A naive sliding window that drops one oldest image per new image rewrites an
// earlier message on every turn, invalidating Anthropic's prompt-cache prefix
// on every single reply once a thread crosses the budget. Instead, when over
// budget we advance the history eviction cutoff in quantized chunks of 25% of
// the budget (maxRequestImages/4 for count, maxRequestBytes/4 for cumulative
// encoded bytes). Because the cutoff is a deterministic step function of
// cumulative history totals, it stays pinned to the exact same message boundary
// across subsequent turns until another 25% chunk of images accumulates, keeping
// earlier messages byte-for-byte identical so prompt caching keeps hitting.
func prepareRequestImages(posts []llm.Post, limits imageLimits) [][]preparedImage {
	prepared := make([][]preparedImage, len(posts))

	lastUserPostIdx := -1
	for i, post := range slices.Backward(posts) {
		if post.Role == llm.PostRoleUser {
			lastUserPostIdx = i
			break
		}
	}

	perImageByteCap := limits.effectiveMaxImageBase64Bytes()
	var candidates []imageCandidate
	historyCount := 0
	totalBytes := 0

	// Pass 1: per-file validation, sniffing, dimension cap, and per-image byte cap.
	for postIdx, post := range posts {
		if post.Role != llm.PostRoleUser || len(post.Files) == 0 {
			continue
		}
		items := make([]preparedImage, len(post.Files))
		for fileIdx, file := range post.Files {
			if !llm.IsSupportedImageMimeType(file.MimeType) {
				items[fileIdx] = preparedImage{placeholder: format.UnsupportedImageType(file.MimeType)}
				continue
			}

			data, err := readFileData(file)
			if err != nil {
				items[fileIdx] = preparedImage{placeholder: format.UnreadableImage()}
				continue
			}

			// The declared type comes from the file extension, not the bytes. A
			// mislabeled image (e.g. a PNG saved as .jpg, or a preview converted
			// to JPEG by Mattermost) is rejected by providers such as Anthropic,
			// so label the image with the type sniffed from its content instead.
			mimeType := sniffImageMimeType(data)
			if !llm.IsSupportedImageMimeType(mimeType) {
				items[fileIdx] = preparedImage{placeholder: format.UnsupportedImageType(mimeType)}
				continue
			}

			var sentW, sentH int
			if cfg, _, err := image.DecodeConfig(bytes.NewReader(data)); err == nil {
				sentW, sentH = cfg.Width, cfg.Height
			}
			meta := omittedImageMeta(file, sentW, sentH)

			if limits.maxDimension > 0 && (sentW > limits.maxDimension || sentH > limits.maxDimension) {
				items[fileIdx] = preparedImage{
					placeholder: format.OmittedImageDimensions(meta, sentW, sentH, limits.maxDimension),
				}
				continue
			}

			encodedBytes := base64.StdEncoding.EncodedLen(len(data))
			if perImageByteCap > 0 && encodedBytes > perImageByteCap {
				items[fileIdx] = preparedImage{
					placeholder: format.OmittedImageSize(meta, encodedBytes, perImageByteCap),
				}
				continue
			}

			items[fileIdx] = preparedImage{
				mimeType: mimeType,
				data:     data,
			}
			candidates = append(candidates, imageCandidate{
				postIdx:      postIdx,
				fileIdx:      fileIdx,
				sentWidth:    sentW,
				sentHeight:   sentH,
				encodedBytes: encodedBytes,
				meta:         meta,
			})
			if postIdx < lastUserPostIdx {
				historyCount++
			}
			totalBytes += encodedBytes
		}
		prepared[postIdx] = items
	}

	// Pass 2: request-wide image count and total base64 byte budget.
	overCount := limits.maxRequestImages > 0 && len(candidates) > limits.maxRequestImages
	overBytes := limits.maxRequestBytes > 0 && totalBytes > limits.maxRequestBytes
	surviving := candidates
	if overCount || overBytes {
		cut := 0
		if overCount {
			countStep := max(1, limits.maxRequestImages/4)
			minDrop := len(candidates) - limits.maxRequestImages
			cutByCount := ((minDrop + countStep - 1) / countStep) * countStep
			cut = max(cut, cutByCount)
		}
		if overBytes {
			byteStep := max(1, limits.maxRequestBytes/4)
			minDropBytes := totalBytes - limits.maxRequestBytes
			targetDropBytes := ((minDropBytes + byteStep - 1) / byteStep) * byteStep
			droppedBytes := 0
			cutByBytes := 0
			for cutByBytes < historyCount && droppedBytes < targetDropBytes {
				droppedBytes += candidates[cutByBytes].encodedBytes
				cutByBytes++
			}
			cut = max(cut, cutByBytes)
		}
		cut = min(cut, historyCount)

		for i := range cut {
			c := candidates[i]
			prepared[c.postIdx][c.fileIdx] = preparedImage{
				placeholder: format.OmittedImageBudget(c.meta),
			}
		}

		// If every history image was evicted and the current turn alone still
		// exceeds the provider's hard limits, keep current-turn images that fit
		// in order and replace the rest with descriptors so the request succeeds.
		if cut == historyCount {
			kept := make([]imageCandidate, 0, len(candidates)-cut)
			keptBytes := 0
			for i := cut; i < len(candidates); i++ {
				c := candidates[i]
				fitsCount := limits.maxRequestImages <= 0 || len(kept)+1 <= limits.maxRequestImages
				fitsBytes := limits.maxRequestBytes <= 0 || keptBytes+c.encodedBytes <= limits.maxRequestBytes
				if fitsCount && fitsBytes {
					kept = append(kept, c)
					keptBytes += c.encodedBytes
				} else {
					prepared[c.postIdx][c.fileIdx] = preparedImage{
						placeholder: format.OmittedImageBudget(c.meta),
					}
				}
			}
			surviving = kept
		} else {
			surviving = candidates[cut:]
		}
	}

	// Pass 3: many-image dimension tightening against the surviving inline count.
	if limits.manyImageThreshold > 0 && limits.manyImageDimension > 0 && len(surviving) > limits.manyImageThreshold {
		for _, c := range surviving {
			if c.sentWidth > limits.manyImageDimension || c.sentHeight > limits.manyImageDimension {
				prepared[c.postIdx][c.fileIdx] = preparedImage{
					placeholder: format.OmittedImageDimensions(c.meta, c.sentWidth, c.sentHeight, limits.manyImageDimension),
				}
			}
		}
	}

	return prepared
}

func omittedImageMeta(file llm.File, sentW, sentH int) format.OmittedImage {
	w, h := file.Width, file.Height
	if w <= 0 || h <= 0 {
		w, h = sentW, sentH
	}
	return format.OmittedImage{
		Name:   file.Name,
		FileID: file.FileID,
		Width:  w,
		Height: h,
	}
}
