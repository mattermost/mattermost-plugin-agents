// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package main

import (
	"fmt"
	"os"

	"github.com/mattermost/mattermost-plugin-agents/v2/mcpserver/tools"
)

const defaultOutputPath = "webapp/src/components/embedded_tool_id_schema.generated.ts"

func main() {
	outPath := defaultOutputPath
	if len(os.Args) > 1 {
		outPath = os.Args[1]
	}

	content, err := tools.GenerateEmbeddedToolIDSchemaTS()
	if err != nil {
		fmt.Fprintf(os.Stderr, "error generating embedded tool ID schema: %v\n", err)
		os.Exit(1)
	}

	if err := os.WriteFile(outPath, []byte(content), 0600); err != nil {
		fmt.Fprintf(os.Stderr, "error writing %s: %v\n", outPath, err)
		os.Exit(1)
	}
}
