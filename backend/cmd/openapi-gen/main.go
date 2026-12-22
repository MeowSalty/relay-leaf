package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"relay-leaf/backend/internal/management"
)

func main() {
	outPath := flag.String("out", filepath.Join("..", "api", "openapi.json"), "output path for OpenAPI 3.1 JSON (use '-' for stdout)")
	flag.Parse()

	spec := management.OpenAPISpec()
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(spec); err != nil {
		fmt.Fprintf(os.Stderr, "openapi-gen: encode OpenAPI spec: %v\n", err)
		os.Exit(1)
	}

	if *outPath == "-" {
		if _, err := os.Stdout.Write(buf.Bytes()); err != nil {
			fmt.Fprintf(os.Stderr, "openapi-gen: write stdout: %v\n", err)
			os.Exit(1)
		}
		return
	}

	dir := filepath.Dir(*outPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "openapi-gen: create output directory %s: %v\n", dir, err)
		os.Exit(1)
	}
	tmp, err := os.CreateTemp(dir, ".openapi-gen-*.tmp")
	if err != nil {
		fmt.Fprintf(os.Stderr, "openapi-gen: create temp file: %v\n", err)
		os.Exit(1)
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	if _, err := tmp.Write(buf.Bytes()); err != nil {
		cleanup()
		fmt.Fprintf(os.Stderr, "openapi-gen: write temp file: %v\n", err)
		os.Exit(1)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		fmt.Fprintf(os.Stderr, "openapi-gen: close temp file: %v\n", err)
		os.Exit(1)
	}
	if err := os.Rename(tmpName, *outPath); err != nil {
		_ = os.Remove(tmpName)
		fmt.Fprintf(os.Stderr, "openapi-gen: rename output file %s: %v\n", *outPath, err)
		os.Exit(1)
	}
}
