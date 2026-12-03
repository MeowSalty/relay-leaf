package policy

import (
	"bytes"
	"fmt"
	"strings"
)

func frameLines(frame []byte) ([]string, error) {
	text := strings.ReplaceAll(strings.ReplaceAll(string(frame), "\r\n", "\n"), "\r", "\n")
	text, ended := strings.CutSuffix(text, "\n\n")
	if !ended || strings.Contains(text, "\n\n") || strings.HasSuffix(text, "\n") || text == "" {
		return nil, fmt.Errorf("%w: expected one complete SSE frame", ErrViewUnknown)
	}
	return strings.Split(text, "\n"), nil
}

func dataField(line string) (string, bool) {
	key, value, _ := strings.Cut(line, ":")
	if key != "data" {
		return "", false
	}
	return strings.TrimPrefix(value, " "), true
}

func frameData(frame []byte) ([]byte, error) {
	lines, err := frameLines(frame)
	if err != nil {
		return nil, err
	}
	var fields []string
	for _, line := range lines {
		if value, ok := dataField(line); ok {
			fields = append(fields, value)
		}
	}
	if len(fields) == 0 {
		return nil, fmt.Errorf("%w: SSE frame has no data field", ErrViewUnknown)
	}
	return []byte(strings.Join(fields, "\n")), nil
}

// ApplyFrameEdit yields zero or one frame. A JSON result replaces data fields
// while keeping event, id, retry, comment, and unknown fields.
func ApplyFrameEdit(frame []byte, edit *BodyEdit, limit int) ([]byte, error) {
	if edit == nil {
		return frame, nil
	}
	if edit.Drop {
		return nil, nil
	}
	if !edit.FrameData {
		if len(edit.Bytes) > limit {
			return nil, ErrBudget
		}
		return edit.Bytes, nil
	}
	lines, err := frameLines(frame)
	if err != nil {
		return nil, err
	}
	var output bytes.Buffer
	budget := byteBudget{remaining: limit}
	written := false
	for _, line := range lines {
		if _, ok := dataField(line); ok {
			if !written {
				if err := budget.spend(len(edit.Bytes) + len("data: \n")); err != nil {
					return nil, err
				}
				output.WriteString("data: ")
				output.Write(edit.Bytes)
				output.WriteByte('\n')
				written = true
			}
			continue
		}
		if err := budget.spend(len(line) + 1); err != nil {
			return nil, err
		}
		output.WriteString(line)
		output.WriteByte('\n')
	}
	if !written {
		return nil, resultError("JSON frame edit requires an existing data field")
	}
	if err := budget.spend(1); err != nil {
		return nil, err
	}
	output.WriteByte('\n')
	return output.Bytes(), nil
}
