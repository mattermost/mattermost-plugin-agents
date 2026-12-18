// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package evals

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mattermost/mattermost-plugin-agents/v2/bifrost"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/prompts"
)

// Default models for each provider. Update these when bumping model versions.
const (
	DefaultOpenAIModel    = "gpt-6.1-terra"
	DefaultAnthropicModel = "claude-sonnet-5-5"
	// DefaultAzureModel is the deployment name in the CI Azure OpenAI resource.
	DefaultAzureModel   = "gpt-6.1-sol"
	DefaultMistralModel = "mistral-large-latest"
	DefaultBedrockModel = "global.anthropic.claude-sonnet-5-5"
	DefaultCohereModel  = "command-a-plus-05-2026"
	DefaultGeminiModel  = "gemini-3.8-flash"
	DefaultVertexModel  = "gemini-3.8-flash"
	// DefaultVertexRegion serves the newest Gemini models, which are not in
	// every regional endpoint.
	DefaultVertexRegion = "global"

	// DefaultGraderModel is pinned separately from DefaultOpenAIModel so that
	// bumping the model under test does not silently change the judge.
	DefaultGraderModel = "gpt-6-luna"
)

type EvalT struct {
	*testing.T
	*Eval

	// name is the provider-level test name results are recorded under, so
	// every trial of an eval shares one name.
	name string
	// recorded counts graded results in the current run; failures holds its
	// assertion messages other than rubric verdicts.
	recorded int
	failures []string
}

// Errorf captures assertion failures (testify reports through it) so they are
// recorded with the run's results.
func (e *EvalT) Errorf(format string, args ...any) {
	e.Helper()
	e.failures = append(e.failures, fmt.Sprintf(format, args...))
	e.T.Errorf(format, args...)
}

type Eval struct {
	LLM       llm.LanguageModel
	GraderLLM llm.LanguageModel
	Prompts   *llm.Prompts

	Provider    string
	Model       string
	GraderModel string

	agent     roleModel
	grader    roleModel
	runNumber int
	usage     *usageMeter
}

// roleModel is the model behind one role, with the names the preflight reports.
type roleModel struct {
	role     string
	provider string
	model    string
	llm      llm.LanguageModel
	// close shuts down the model's client and any stand-in server.
	close func()
}

// shutdown releases what the role's model holds.
func (r roleModel) shutdown() {
	if r.close != nil {
		r.close()
	}
}

// simpleProviders describes providers that need only an API key and a model.
// Providers with extra requirements (azure, openaicompatible, bedrock) are
// handled as explicit branches in serviceConfigFor.
var simpleProviders = map[string]struct {
	serviceType  string
	keyEnv       string
	modelEnv     string
	defaultModel string
}{
	"openai":    {llm.ServiceTypeOpenAI, "OPENAI_API_KEY", "OPENAI_MODEL", DefaultOpenAIModel},
	"anthropic": {llm.ServiceTypeAnthropic, "ANTHROPIC_API_KEY", "ANTHROPIC_MODEL", DefaultAnthropicModel},
	"mistral":   {llm.ServiceTypeMistral, "MISTRAL_API_KEY", "MISTRAL_MODEL", DefaultMistralModel},
	"cohere":    {llm.ServiceTypeCohere, "COHERE_API_KEY", "COHERE_MODEL", DefaultCohereModel},
	"gemini":    {llm.ServiceTypeGemini, "GEMINI_API_KEY", "GEMINI_MODEL", DefaultGeminiModel},
}

// agentUnderTest mirrors the defaults of an agent created in the admin UI, so
// evals exercise the same provider settings customers get out of the box.
var agentUnderTest = llm.BotConfig{ReasoningEnabled: true}

// graderAgent keeps grading cheap and stable; reasoning adds latency and
// variance without improving rubric checks.
var graderAgent = llm.BotConfig{ReasoningEnabled: false}

// openAIGraderAgent grades at low effort: at none, gpt-6-luna fails borderline
// rubrics such as a bare emoji name about half the time.
var openAIGraderAgent = llm.BotConfig{ReasoningEnabled: true, ReasoningEffort: "low"}

// openAIServiceTierEnv selects the OpenAI processing tier for eval requests,
// for example "flex", which costs half as much in exchange for latency.
const openAIServiceTierEnv = "OPENAI_SERVICE_TIER"

// resolveModel picks the model to use: the explicit override, then the
// provider's model environment variable, then the provider default.
func resolveModel(override, modelEnv, defaultModel string) string {
	if override != "" {
		return override
	}
	if model := os.Getenv(modelEnv); model != "" {
		return model
	}
	return defaultModel
}

// serviceConfigFor builds the service configuration an admin would create for
// the provider, reading credentials from environment variables.
func serviceConfigFor(providerName string, modelOverride string) (llm.ServiceConfig, error) {
	name := strings.ToLower(providerName)

	if p, ok := simpleProviders[name]; ok {
		apiKey := os.Getenv(p.keyEnv)
		if apiKey == "" {
			return llm.ServiceConfig{}, fmt.Errorf("%s environment variable is not set", p.keyEnv)
		}
		return llm.ServiceConfig{
			ID:           name,
			Type:         p.serviceType,
			APIKey:       apiKey,
			DefaultModel: resolveModel(modelOverride, p.modelEnv, p.defaultModel),
			// New services default to the Responses API in the admin UI.
			UseResponsesAPI: name == "openai",
		}, nil
	}

	switch name {
	case "azure":
		apiKey := os.Getenv("AZURE_OPENAI_API_KEY")
		if apiKey == "" {
			return llm.ServiceConfig{}, errors.New("AZURE_OPENAI_API_KEY environment variable is not set")
		}
		apiURL := os.Getenv("AZURE_OPENAI_ENDPOINT")
		if apiURL == "" {
			return llm.ServiceConfig{}, errors.New("AZURE_OPENAI_ENDPOINT environment variable is not set")
		}
		return llm.ServiceConfig{
			ID:           name,
			Type:         llm.ServiceTypeAzure,
			APIKey:       apiKey,
			APIURL:       apiURL,
			DefaultModel: resolveModel(modelOverride, "AZURE_OPENAI_MODEL", DefaultAzureModel),
			// New services default to the Responses API in the admin UI.
			UseResponsesAPI: true,
		}, nil

	case "openaicompatible":
		apiURL := os.Getenv("OPENAI_COMPATIBLE_API_URL")
		if apiURL == "" {
			return llm.ServiceConfig{}, errors.New("OPENAI_COMPATIBLE_API_URL environment variable is not set")
		}
		model := resolveModel(modelOverride, "OPENAI_COMPATIBLE_MODEL", "")
		if model == "" {
			return llm.ServiceConfig{}, errors.New("OPENAI_COMPATIBLE_MODEL environment variable is not set")
		}
		return llm.ServiceConfig{
			ID:   name,
			Type: llm.ServiceTypeOpenAICompatible,
			// API key is optional for local LLMs
			APIKey:       os.Getenv("OPENAI_COMPATIBLE_API_KEY"),
			APIURL:       apiURL,
			DefaultModel: model,
		}, nil

	case "bedrock":
		region := os.Getenv("AWS_BEDROCK_REGION")
		if region == "" {
			return llm.ServiceConfig{}, errors.New("AWS_BEDROCK_REGION environment variable is not set")
		}
		return llm.ServiceConfig{
			ID:                 name,
			Type:               llm.ServiceTypeBedrock,
			Region:             region,
			AWSAccessKeyID:     os.Getenv("AWS_ACCESS_KEY_ID"),
			AWSSecretAccessKey: os.Getenv("AWS_SECRET_ACCESS_KEY"),
			DefaultModel:       resolveModel(modelOverride, "AWS_BEDROCK_MODEL", DefaultBedrockModel),
		}, nil

	case "vertex":
		projectID := os.Getenv("VERTEX_PROJECT_ID")
		if projectID == "" {
			return llm.ServiceConfig{}, errors.New("VERTEX_PROJECT_ID environment variable is not set")
		}
		region := os.Getenv("VERTEX_REGION")
		if region == "" {
			region = DefaultVertexRegion
		}
		return llm.ServiceConfig{
			ID:              name,
			Type:            llm.ServiceTypeVertex,
			VertexProjectID: projectID,
			Region:          region,
			// Empty uses Application Default Credentials.
			VertexAuthCredentials: os.Getenv("VERTEX_AUTH_CREDENTIALS"),
			DefaultModel:          resolveModel(modelOverride, "VERTEX_MODEL", DefaultVertexModel),
		}, nil

	default:
		return llm.ServiceConfig{}, fmt.Errorf("unknown provider: %s", providerName)
	}
}

// chainSeparator joins the providers of a fallback chain in a provider name:
// "anthropic+openai" is an Anthropic service with an OpenAI fallback.
const chainSeparator = "+"

// unavailableProvider names a primary that rejects every request, for chains
// such as "unavailable+openai" that test the fallback serving every request.
const unavailableProvider = "unavailable"

// providerChain is the services an admin would configure for a provider name,
// with the server that stands in for every unavailable provider in it.
type providerChain struct {
	services    []llm.ServiceConfig
	unavailable *httptest.Server
}

// close stops the chain's stand-in server, if it has one.
func (c providerChain) close() {
	if c.unavailable != nil {
		c.unavailable.Close()
	}
}

// unavailableService is an Anthropic service at url that rejects every
// request, so a chain that starts with it runs every eval through a real
// failover.
func unavailableService(id, url string) llm.ServiceConfig {
	return llm.ServiceConfig{
		ID:           id,
		Type:         llm.ServiceTypeAnthropic,
		APIKey:       "unavailable",
		APIURL:       url,
		DefaultModel: DefaultAnthropicModel,
	}
}

func newUnavailableServer() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"type":"error","error":{"type":"authentication_error","message":"unavailable for evals"}}`))
	}))
}

// serviceChainFor builds the services an admin would configure for a provider
// name: one provider, or a fallback chain of providers joined by "+". The
// model override applies to the primary, which the agent runs. The caller
// closes the chain.
func serviceChainFor(providerName string, modelOverride string) (_ providerChain, err error) {
	names := strings.Split(strings.ToLower(providerName), chainSeparator)
	chain := providerChain{services: make([]llm.ServiceConfig, 0, len(names))}
	defer func() {
		if err != nil {
			chain.close()
		}
	}()
	seen := map[string]int{}
	for i, name := range names {
		name = strings.TrimSpace(name)
		if name == "" {
			return providerChain{}, fmt.Errorf("provider chain %q has an empty entry", providerName)
		}
		override := ""
		if i == 0 {
			override = modelOverride
		}
		var svc llm.ServiceConfig
		if name == unavailableProvider {
			if chain.unavailable == nil {
				chain.unavailable = newUnavailableServer()
			}
			svc = unavailableService(name, chain.unavailable.URL)
		} else if svc, err = serviceConfigFor(name, override); err != nil {
			return providerChain{}, err
		}
		// A provider may appear twice in a chain, for example with two models.
		seen[name]++
		if seen[name] > 1 {
			svc.ID = fmt.Sprintf("%s-%d", name, seen[name])
		}
		chain.services = append(chain.services, svc)
	}
	for i := range len(chain.services) - 1 {
		chain.services[i].FallbackServiceID = chain.services[i+1].ID
	}
	return chain, nil
}

// createProvider builds the provider through the same bifrost service and
// agent construction the plugin uses for configured agents.
func createProvider(providerName string, modelOverride string, agent llm.BotConfig) (roleModel, error) {
	chain, err := serviceChainFor(providerName, modelOverride)
	if err != nil {
		return roleModel{}, err
	}

	client, err := bifrost.NewServiceClient(chain.services[0], chain.services[1:])
	if err != nil {
		chain.close()
		return roleModel{}, err
	}
	client.WarmModelLimits()

	agentLLM, err := client.ForAgent(agent)
	if err != nil {
		client.Shutdown()
		chain.close()
		return roleModel{}, err
	}
	return roleModel{
		provider: strings.ToLower(providerName),
		model:    chain.servingModel(),
		llm:      agentLLM,
		close: func() {
			client.Shutdown()
			chain.close()
		},
	}, nil
}

// servingModel is the model expected to answer: the first service's that is
// not an unavailable provider.
func (c providerChain) servingModel() string {
	for _, svc := range c.services {
		if c.unavailable == nil || svc.APIURL != c.unavailable.URL {
			return svc.DefaultModel
		}
	}
	return c.services[0].DefaultModel
}

func NewEval() (*Eval, error) {
	// Default to OpenAI for backward compatibility
	return NewEvalWithProvider("openai")
}

// NewEvalWithProvider creates an Eval instance with a specific provider
func NewEvalWithProvider(providerName string) (*Eval, error) {
	// Setup prompts
	prompts, err := llm.NewPrompts(prompts.PromptsFolder)
	if err != nil {
		return nil, err
	}

	// Create provider (uses environment variables)
	agent, err := createProvider(providerName, "", agentUnderTest)
	if err != nil {
		return nil, err
	}
	agent.role = "model under test"
	meter := &usageMeter{}
	agent.llm = agent.metered(meter, false)

	// Setup grader LLM (separate from main LLM)
	grader, err := createGraderLLM()
	if err != nil {
		agent.shutdown()
		return nil, fmt.Errorf("failed to create grader LLM: %w", err)
	}
	grader.role = "grader"
	grader.llm = grader.metered(meter, true)

	return &Eval{
		Prompts:     prompts,
		LLM:         agent.llm,
		GraderLLM:   grader.llm,
		Provider:    agent.provider,
		Model:       agent.model,
		GraderModel: grader.model,
		agent:       agent,
		grader:      grader,
		usage:       meter,
	}, nil
}

// Close shuts down the eval's models.
func (e *Eval) Close() {
	e.agent.shutdown()
	e.grader.shutdown()
}

// metered wraps the role's model so its token usage is recorded with each
// trial and requests to an OpenAI service in its chain use the configured
// service tier; other providers ignore it.
func (r roleModel) metered(meter *usageMeter, grader bool) llm.LanguageModel {
	tier := ""
	if slices.Contains(strings.Split(r.provider, chainSeparator), "openai") {
		tier = os.Getenv(openAIServiceTierEnv)
	}
	return &meteredLLM{LanguageModel: r.llm, meter: meter, grader: grader, model: r.model, serviceTier: tier}
}

// createGraderLLM creates a separate LLM for grading based on environment variables.
// Defaults to OpenAI if not specified.
func createGraderLLM() (roleModel, error) {
	graderProvider := os.Getenv("GRADER_LLM_PROVIDER")
	if graderProvider == "" {
		graderProvider = "openai"
	}

	graderModel := os.Getenv("GRADER_LLM_MODEL")
	if graderModel == "" && graderProvider == "openai" {
		graderModel = DefaultGraderModel
	}

	agent := graderAgent
	if graderProvider == "openai" {
		agent = openAIGraderAgent
	}
	return createProvider(graderProvider, graderModel, agent)
}

func NumEvalsOrSkip(t *testing.T) int {
	t.Helper()
	numEvals, err := strconv.Atoi(os.Getenv("GOEVALS"))
	if err != nil || numEvals < 1 {
		t.Skip("Skipping evals. Use GOEVALS=1 flag to run.")
	}

	return numEvals
}

func Run(t *testing.T, name string, f func(e *EvalT)) {
	numEvals := NumEvalsOrSkip(t)

	// Get list of providers to test
	providers := getProvidersToTest()

	// Run evaluations for each provider
	for _, providerName := range providers {
		// Try to create eval for this provider
		eval, err := NewEvalWithProvider(providerName)
		if err != nil {
			t.Logf("Skipping %s provider: %v", providerName, err)
			continue
		}
		t.Cleanup(eval.Close)

		e := &EvalT{T: t, Eval: eval}

		// Prefix test name with provider
		testName := fmt.Sprintf("[%s] %s", providerName, name)

		t.Run(testName, func(t *testing.T) {
			e.name = t.Name()
			// Each trial is a subtest so a require failure, which ends the
			// running test, does not skip the remaining trials.
			for i := range numEvals {
				t.Run(fmt.Sprintf("run_%d", i), func(t *testing.T) {
					e.T = t
					e.runNumber = i
					runOnce(e, f)
				})
			}
		})
	}
}

// runOnce runs a single trial. The deferred recording also runs when a require
// assertion stops the trial early via runtime.Goexit.
func runOnce(e *EvalT, f func(e *EvalT)) {
	e.recorded = 0
	e.failures = nil
	defer func() {
		if line, ok := failureLine(e.recorded, e.failures, e.Failed()); ok {
			if usage := e.usage.snapshot(); usage != (TrialUsage{}) {
				line.Usage = &usage
			}
			writeLogLine(e, line)
		}
	}()

	for _, role := range []roleModel{e.agent, e.grader} {
		if err := preflight(role); err != nil {
			e.Errorf("%v", err)
			e.FailNow()
		}
	}
	e.usage.reset()
	f(e)
}

var (
	preflightMu      sync.Mutex
	preflightResults = map[string]error{}
)

// preflight sends one tiny request per provider and model, once per test
// binary, so a credential or model-access problem fails every eval at once
// with an error that names the model instead of repeating per eval. Transient
// errors (rate limits, server errors) are retried and never cached, so they
// cost at most the evals that hit them.
func preflight(role roleModel) error {
	key := role.provider + "/" + role.model
	preflightMu.Lock()
	defer preflightMu.Unlock()
	if err, done := preflightResults[key]; done {
		return err
	}

	var err error
	for attempt := 0; ; attempt++ {
		err = preflightRequest(role)
		if err == nil || !isTransientProviderError(err) || attempt == len(preflightBackoff) {
			break
		}
		time.Sleep(preflightBackoff[attempt])
	}
	if err != nil {
		err = fmt.Errorf("%s %s/%s is unusable: %w%s", role.role, role.provider, role.model, err, preflightHint(err))
		if isTransientProviderError(err) {
			return err
		}
	}
	preflightResults[key] = err
	return err
}

func preflightRequest(role roleModel) error {
	ctx, cancel := context.WithTimeout(context.Background(), preflightTimeout)
	defer cancel()
	_, err := role.llm.ChatCompletionNoStream(ctx, llm.CompletionRequest{
		Posts:     []llm.Post{{Role: llm.PostRoleUser, Message: "Reply with the word OK."}},
		Context:   llm.NewContext(),
		Operation: llm.OperationEvalGrading,
	}, llm.WithMaxGeneratedTokens(64), llm.WithReasoningDisabled(), llm.WithToolsDisabled())
	return err
}

const preflightTimeout = 2 * time.Minute

// preflightBackoff is on top of bifrost's own short retries, long enough for
// per-minute rate limits to reset.
var preflightBackoff = []time.Duration{15 * time.Second, 45 * time.Second}

// isTransientProviderError reports rate limits, server errors, and timeouts.
// Bifrost reports rejected credentials as status 502 and exhausted quota as
// status 429, neither of which is transient.
func isTransientProviderError(err error) bool {
	msg := err.Error()
	if strings.Contains(msg, "upstream_credentials_exhausted") || strings.Contains(msg, "insufficient_quota") {
		return false
	}
	for _, marker := range []string{"status=429", "status=500", "status=502", "status=503", "status=504", "rate_limit", "context deadline exceeded"} {
		if strings.Contains(msg, marker) {
			return true
		}
	}
	return false
}

// preflightHint explains errors whose provider message bifrost discards.
func preflightHint(err error) string {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "upstream_credentials_exhausted"), strings.Contains(msg, "status=401"), strings.Contains(msg, "status=403"):
		return ". The provider rejected the request as unauthorized: check that the API key is valid and that its project has access to this model"
	case strings.Contains(msg, "DeploymentNotFound"), strings.Contains(msg, "model_not_found"):
		return ". The model or deployment does not exist for these credentials: set the provider's model variable or create it"
	default:
		return ""
	}
}

// allProviders is what LLM_PROVIDER=all runs. Besides every provider alone,
// it runs fallback chains whose request path differs from the primary's own:
// a primary that the Responses API reaches only through its fallback, and a
// failover that every request takes.
var allProviders = []string{
	"openai", "anthropic", "azure", "mistral", "bedrock", "cohere", "gemini", "vertex",
	"anthropic+openai", "bedrock+openai", "cohere+openai", "gemini+openai", "vertex+openai",
	"unavailable+openai", "unavailable+gemini",
}

// getProvidersToTest returns the list of providers to test based on LLM_PROVIDER env var
func getProvidersToTest() []string {
	providerEnv := os.Getenv("LLM_PROVIDER")
	if providerEnv == "" {
		providerEnv = "all"
	}

	providerEnv = strings.ToLower(strings.TrimSpace(providerEnv))

	// Handle "all" case
	if providerEnv == "all" {
		return slices.Clone(allProviders)
	}

	// Handle comma-separated list (a single provider is a one-element list)
	providers := strings.Split(providerEnv, ",")
	result := make([]string, 0, len(providers))
	for _, p := range providers {
		p = strings.TrimSpace(p)
		if p != "" {
			result = append(result, p)
		}
	}
	return result
}
