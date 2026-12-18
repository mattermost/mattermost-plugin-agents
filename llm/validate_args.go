// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package llm

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/google/jsonschema-go/jsonschema"
)

const maxArgumentJSONDepth = 64

// CompileArgumentSchema resolves a tool's input schema into a reusable
// validator. Accepts *jsonschema.Schema or any JSON-marshalable schema
// representation (e.g. map[string]any from an MCP server). Returns (nil, nil)
// when schema is nil.
func CompileArgumentSchema(schema any) (*jsonschema.Resolved, error) {
	if schema == nil {
		return nil, nil
	}

	if s, ok := schema.(*jsonschema.Schema); ok {
		if s == nil {
			return nil, nil
		}
		return s.Resolve(nil)
	}

	raw, err := json.Marshal(schema)
	if err != nil {
		return nil, fmt.Errorf("marshal argument schema: %w", err)
	}
	var s jsonschema.Schema
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, fmt.Errorf("unmarshal argument schema: %w", err)
	}
	return s.Resolve(nil)
}

// ValidateJSONArguments checks raw tool arguments for duplicate JSON keys and
// validates them strictly against resolved (exact property names,
// additionalProperties, required fields, types, and array bounds). Empty input
// is treated as "{}".
func ValidateJSONArguments(raw json.RawMessage, resolved *jsonschema.Resolved) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		trimmed = []byte("{}")
	}

	if err := rejectDuplicateJSONKeys(trimmed); err != nil {
		return err
	}

	if resolved == nil {
		return nil
	}

	var instance any
	if err := json.Unmarshal(trimmed, &instance); err != nil {
		return fmt.Errorf("invalid JSON arguments: %w", err)
	}

	return resolved.Validate(instance)
}

func rejectDuplicateJSONKeys(raw []byte) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := walkJSONValue(dec, 0); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return fmt.Errorf("unexpected trailing JSON content")
	}
	return nil
}

func walkJSONValue(dec *json.Decoder, depth int) error {
	if depth > maxArgumentJSONDepth {
		return fmt.Errorf("JSON nesting depth exceeds %d", maxArgumentJSONDepth)
	}

	tok, err := dec.Token()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return fmt.Errorf("unexpected end of JSON input")
		}
		return fmt.Errorf("invalid JSON arguments: %w", err)
	}

	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}

	switch delim {
	case '{':
		seen := make(map[string]struct{})
		for dec.More() {
			keyTok, keyErr := dec.Token()
			if keyErr != nil {
				return fmt.Errorf("invalid JSON object key: %w", keyErr)
			}
			key, isStr := keyTok.(string)
			if !isStr {
				return fmt.Errorf("expected string JSON object key")
			}
			if _, dup := seen[key]; dup {
				return fmt.Errorf("duplicate JSON key %q", key)
			}
			seen[key] = struct{}{}
			if valErr := walkJSONValue(dec, depth+1); valErr != nil {
				return valErr
			}
		}
		if _, endErr := dec.Token(); endErr != nil {
			return fmt.Errorf("invalid JSON object terminator: %w", endErr)
		}
	case '[':
		for dec.More() {
			if elemErr := walkJSONValue(dec, depth+1); elemErr != nil {
				return elemErr
			}
		}
		if _, endErr := dec.Token(); endErr != nil {
			return fmt.Errorf("invalid JSON array terminator: %w", endErr)
		}
	}

	return nil
}
