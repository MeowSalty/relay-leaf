package policy

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDocumentationStarlarkExamplesCompile(t *testing.T) {
	t.Parallel()

	repoRoot := filepath.Clean(filepath.Join("..", "..", ".."))
	docFiles := []struct {
		relPath   string
		minBlocks int
	}{
		{relPath: filepath.Join("docs", "policies", "examples.md"), minBlocks: 4},
		{relPath: filepath.Join("docs", "public", "llms-starlark.txt"), minBlocks: 5},
	}

	for _, doc := range docFiles {
		doc := doc
		t.Run(filepath.ToSlash(doc.relPath), func(t *testing.T) {
			t.Parallel()

			fullPath := filepath.Join(repoRoot, doc.relPath)
			raw, err := os.ReadFile(fullPath)
			if err != nil {
				t.Fatalf("read %s: %v", fullPath, err)
			}

			blocks := extractFencedPythonBlocks(string(raw))
			if len(blocks) < doc.minBlocks {
				t.Fatalf("%s: expected at least %d ```python blocks, got %d", doc.relPath, doc.minBlocks, len(blocks))
			}

			for i, block := range blocks {
				name := fmt.Sprintf("%s#block-%d(line-%d)", filepath.ToSlash(doc.relPath), i+1, block.startLine)
				if _, err := Compile(name, block.code); err != nil {
					t.Errorf("%s failed policy.Compile: %v", name, err)
				}
			}
		})
	}
}

func TestLLMStarlarkSpecCoversHostHooks(t *testing.T) {
	t.Parallel()

	specPath := filepath.Clean(filepath.Join("..", "..", "..", "docs", "public", "llms-starlark.txt"))
	raw, err := os.ReadFile(specPath)
	if err != nil {
		t.Fatalf("read %s: %v", specPath, err)
	}
	content := string(raw)

	for _, w := range windows {
		if !strings.Contains(content, string(w)) {
			t.Errorf("llms-starlark.txt missing hook %q", w)
		}
	}
}

func TestFrontendPolicyTemplatesCompile(t *testing.T) {
	t.Parallel()

	assistPath := filepath.Clean(filepath.Join("..", "..", "..", "frontend", "src", "policy-assist.ts"))
	raw, err := os.ReadFile(assistPath)
	if err != nil {
		t.Fatalf("read %s: %v", assistPath, err)
	}

	templates := extractTemplateSources(string(raw))
	if len(templates) < 5 {
		t.Fatalf("expected at least 5 frontend policy templates in %s, got %d", assistPath, len(templates))
	}

	for i, tpl := range templates {
		name := fmt.Sprintf("frontend/src/policy-assist.ts#template-%d(line-%d)", i+1, tpl.startLine)
		if _, err := Compile(name, tpl.code); err != nil {
			t.Errorf("%s failed policy.Compile: %v", name, err)
		}
	}
}

type fencedBlock struct {
	startLine int
	code      string
}

func extractTemplateSources(tsSource string) []fencedBlock {
	normalized := strings.ReplaceAll(tsSource, "\r\n", "\n")
	const marker = "source: `"
	var blocks []fencedBlock
	offset := 0

	for {
		idx := strings.Index(normalized[offset:], marker)
		if idx < 0 {
			break
		}
		start := offset + idx + len(marker)
		endRel := strings.IndexByte(normalized[start:], '`')
		if endRel < 0 {
			break
		}
		end := start + endRel
		startLine := strings.Count(normalized[:start], "\n") + 1
		blocks = append(blocks, fencedBlock{
			startLine: startLine,
			code:      normalized[start:end] + "\n",
		})
		offset = end + 1
	}
	return blocks
}

func extractFencedPythonBlocks(markdown string) []fencedBlock {
	lines := strings.Split(strings.ReplaceAll(markdown, "\r\n", "\n"), "\n")
	var blocks []fencedBlock
	inBlock := false
	startLine := 0
	var current []string

	for idx, line := range lines {
		trimmed := strings.TrimSpace(line)
		if !inBlock {
			if trimmed == "```python" || trimmed == "```starlark" {
				inBlock = true
				startLine = idx + 2
				current = current[:0]
			}
			continue
		}
		if trimmed == "```" {
			blocks = append(blocks, fencedBlock{
				startLine: startLine,
				code:      strings.Join(current, "\n") + "\n",
			})
			inBlock = false
			continue
		}
		current = append(current, line)
	}
	return blocks
}
