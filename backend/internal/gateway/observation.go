package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"relay-leaf/backend/internal/observation"
	"relay-leaf/backend/internal/policy"
	"strconv"
	"strings"
	"time"
)

type capturedBody struct {
	io.ReadCloser
	capture  *observation.Capture
	complete bool
}

func (body *capturedBody) Read(buffer []byte) (int, error) {
	n, err := body.ReadCloser.Read(buffer)
	if n > 0 {
		_, _ = body.capture.Write(buffer[:n])
	}
	if err == io.EOF {
		body.complete = true
	}
	return n, err
}

func (r *Runtime) Observe(ctx context.Context) {
	reclaim := time.NewTicker(time.Minute)
	defer reclaim.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-reclaim.C:
			limited, cancel := context.WithTimeout(ctx, 5*time.Second)
			_ = r.store.TrimObservations(limited, now)
			cancel()
		case record := <-r.observations:
			value := struct {
				observation.Request
				UsageViews observation.UsageViews `json:"usage_views"`
			}{Request: record, UsageViews: record.UsageViews()}
			encoded, err := json.Marshal(value)
			if err != nil {
				continue
			}
			limited, cancel := context.WithTimeout(ctx, 5*time.Second)
			_ = r.store.SaveObservation(limited, record.ID, record.StartedAt, record.CallerID, encoded)
			cancel()
		}
	}
}

type responseDelivery struct {
	http.ResponseWriter
	started bool
	failed  bool
}

type diagnosticPolicy struct {
	text        bool
	secret      []string
	attachments []policyAttachment
}

func (d diagnosticPolicy) add(record *observation.Request, attempt int, window policy.Window, err error, index int) {
	if record == nil || len(record.Diagnostics) >= 8 {
		return
	}
	category := "policy_error"
	if errors.Is(err, policy.ErrBudget) {
		category = "budget"
	}
	if errors.Is(err, policy.ErrOutput) {
		category = "invalid_output"
	}
	if errors.Is(err, policy.ErrInput) {
		category = "invalid_input"
	}
	entry := observation.Diagnostic{Attempt: attempt, Window: string(window), Category: category, At: time.Now().UTC(), TextState: "disabled"}
	if index < len(d.attachments) {
		active := d.attachments[index]
		entry.PolicyID = strconv.FormatInt(active.owner.PolicyID, 10)
		entry.Revision = active.content
	}
	if d.text {
		var structured *policy.Error
		if errors.As(err, &structured) {
			entry.Text, entry.TextState = structured.DiagnosticText(), "saved"
			for _, secret := range d.secret {
				if secret != "" {
					entry.Text = strings.ReplaceAll(entry.Text, secret, "[redacted]")
				}
			}
			if len(entry.Text) > 512 {
				entry.Text = strings.ToValidUTF8(entry.Text[:512], "")
				entry.Truncated = true
			}
		} else {
			entry.TextState = "unavailable"
		}
	}
	record.Diagnostics = append(record.Diagnostics, entry)
}

func (d *responseDelivery) Write(body []byte) (int, error) {
	n, err := d.ResponseWriter.Write(body)
	d.failed = d.failed || err != nil
	return n, err
}

func (d *responseDelivery) Unwrap() http.ResponseWriter { return d.ResponseWriter }

func commitUpstream(w http.ResponseWriter, response *http.Response) {
	if delivery, ok := w.(*responseDelivery); ok {
		delivery.started = true
	}
	copyHeaders(w.Header(), response.Header)
	w.WriteHeader(response.StatusCode)
}
