// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package llm

import (
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"text/template"
	"text/template/parse"
	"unicode/utf8"

	"github.com/mattermost/mattermost-plugin-agents/v2/format"
)

type Prompts struct {
	templates *template.Template
}

const (
	PromptExtension = "tmpl"

	// MaxPromptTemplateRunes caps the length of a user-authored prompt template.
	MaxPromptTemplateRunes = 64 << 10

	// MaxRenderedPromptBytes caps the rendered output size of a user-authored prompt template.
	MaxRenderedPromptBytes = 64 << 10
)

var (
	// ErrInvalidTemplate is returned when a user-authored template exceeds size
	// limits or contains unsupported syntax.
	ErrInvalidTemplate = errors.New("invalid template")

	// ErrRenderedTemplateTooLarge is returned when rendered output exceeds the
	// configured byte limit.
	ErrRenderedTemplateTooLarge = errors.New("rendered output exceeds maximum allowed size")
)

// EscapePromptContent replaces angle brackets in user-generated content to prevent
// injection of fake XML structural elements into prompt templates.
func EscapePromptContent(s string) string {
	s = strings.ReplaceAll(s, "<", "&lt;")
	s = strings.ReplaceAll(s, ">", "&gt;")
	return s
}

func NewPrompts(input fs.FS) (*Prompts, error) {
	funcMap := template.FuncMap{
		"escapeContent": EscapePromptContent,
		"formatTime":    format.TimeFromMillis,
	}
	templates, err := template.New("").Funcs(funcMap).ParseFS(input, "*.tmpl")
	if err != nil {
		return nil, fmt.Errorf("unable to parse prompt templates: %w", err)
	}

	return &Prompts{
		templates: templates,
	}, nil
}

func withPromptExtension(filename string) string {
	return filename + "." + PromptExtension
}

// ParseSimpleTemplate parses a user-authored template that allows only plain
// text, template comments, and single-segment field placeholders ({{.Field}}).
func ParseSimpleTemplate(templateCode string) (*template.Template, error) {
	if len(templateCode) > MaxPromptTemplateRunes*utf8.UTFMax || utf8.RuneCountInString(templateCode) > MaxPromptTemplateRunes {
		return nil, fmt.Errorf("%w: template must be at most %d characters", ErrInvalidTemplate, MaxPromptTemplateRunes)
	}

	const primaryName = "template"
	tree, err := parseSimpleTemplateTree(primaryName, templateCode)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidTemplate, err)
	}
	if strings.Contains(templateCode, "define") {
		if _, checkErr := parseSimpleTemplateTree("template_check", templateCode); checkErr != nil {
			return nil, fmt.Errorf("%w: %w", ErrInvalidTemplate, checkErr)
		}
	}

	tmpl, err := template.New(primaryName).Option("missingkey=zero").AddParseTree(primaryName, tree)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidTemplate, err)
	}
	return tmpl, nil
}

func parseSimpleTemplateTree(name, templateCode string) (*parse.Tree, error) {
	treeSet := make(map[string]*parse.Tree)
	root := parse.New(name)
	if _, err := root.Parse(templateCode, "", "", treeSet); err != nil {
		return nil, err
	}
	if len(treeSet) != 1 || treeSet[name] != root {
		return nil, errors.New("nested template definitions are not supported")
	}
	if err := validateSimpleTemplateNodes(root.Root); err != nil {
		return nil, err
	}
	return root, nil
}

func validateSimpleTemplateNodes(root *parse.ListNode) error {
	if root == nil {
		return nil
	}
	for _, node := range root.Nodes {
		switch n := node.(type) {
		case *parse.TextNode, *parse.CommentNode:
			continue
		case *parse.ActionNode:
			if !isSimplePlaceholderAction(n) {
				return errors.New("only simple field placeholders are supported")
			}
		default:
			return errors.New("only plain text, comments, and simple field placeholders are supported")
		}
	}
	return nil
}

func isSimplePlaceholderAction(action *parse.ActionNode) bool {
	if action == nil || action.Pipe == nil {
		return false
	}
	if len(action.Pipe.Decl) != 0 || action.Pipe.IsAssign {
		return false
	}
	if len(action.Pipe.Cmds) != 1 {
		return false
	}
	cmd := action.Pipe.Cmds[0]
	if cmd == nil || len(cmd.Args) != 1 {
		return false
	}
	field, ok := cmd.Args[0].(*parse.FieldNode)
	return ok && len(field.Ident) == 1
}

type cappedBuffer struct {
	buf   strings.Builder
	limit int
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	if len(p) > b.limit-b.buf.Len() {
		return 0, ErrRenderedTemplateTooLarge
	}
	return b.buf.Write(p)
}

// RenderSimpleTemplate parses and executes a user-authored template while
// capping the rendered output to maxBytes bytes.
func RenderSimpleTemplate(templateCode string, data any, maxBytes int) (string, error) {
	tmpl, err := ParseSimpleTemplate(templateCode)
	if err != nil {
		return "", err
	}

	buf := cappedBuffer{limit: maxBytes}
	if execErr := tmpl.Execute(&buf, data); execErr != nil {
		if errors.Is(execErr, ErrRenderedTemplateTooLarge) {
			return "", fmt.Errorf("%w: %w", ErrInvalidTemplate, execErr)
		}
		return "", fmt.Errorf("unable to execute template: %w", execErr)
	}
	return buf.buf.String(), nil
}

func (p *Prompts) FormatString(templateCode string, data any) (string, error) {
	rendered, err := RenderSimpleTemplate(templateCode, data, MaxRenderedPromptBytes)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(rendered), nil
}

func (p *Prompts) Format(templateName string, context *Context) (string, error) {
	tmpl := p.templates.Lookup(withPromptExtension(templateName))
	if tmpl == nil {
		return "", errors.New("template not found")
	}

	return p.execute(tmpl, context)
}

func (p *Prompts) execute(template *template.Template, data *Context) (string, error) {
	out := &strings.Builder{}
	if err := template.Execute(out, data); err != nil {
		return "", fmt.Errorf("unable to execute template: %w", err)
	}
	return strings.TrimSpace(out.String()), nil
}
