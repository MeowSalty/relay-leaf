package observation

import (
	"math/big"
	"sort"
	"time"
)

type Counter struct {
	Value      string `json:"value"`
	Source     string `json:"source"`
	Event      int    `json:"event,omitempty"`
	Incomplete bool   `json:"incomplete,omitempty"`
}

type Usage struct {
	Source       string             `json:"source"`
	Role         string             `json:"role"`
	Counters     map[string]Counter `json:"counters,omitempty"`
	Previous     map[string]Counter `json:"previous,omitempty"`
	Unknown      map[string]string  `json:"unknown,omitempty"`
	Event        int                `json:"event,omitempty"`
	Completeness string             `json:"completeness"`
}

type Report struct {
	Native      string `json:"native"`
	Operation   string `json:"operation"`
	Model       string `json:"model,omitempty"`
	ModelSource string `json:"model_source,omitempty"`
	ModelEvent  int    `json:"model_event,omitempty"`
	Usage       *Usage `json:"usage,omitempty"`
	Terminal    string `json:"terminal,omitempty"`
	Observation string `json:"observation"`
	Issue       string `json:"issue,omitempty"`
}

type Attempt struct {
	StartedAt      time.Time `json:"started_at,omitzero"`
	FinishedAt     time.Time `json:"finished_at,omitzero"`
	Sending        string    `json:"sending,omitempty"`
	TransportError string    `json:"transport_error,omitempty"`
	UpstreamID     int64     `json:"upstream_id,string,omitempty"`
	CredentialID   int64     `json:"credential_id,string,omitempty"`
	Native         string    `json:"native,omitempty"`
	Version        string    `json:"version,omitempty"`
	Operation      string    `json:"operation,omitempty"`
	WireModel      string    `json:"wire_model,omitempty"`
	ReportedModel  string    `json:"reported_model,omitempty"`
	Status         int       `json:"status,omitempty"`
	State          string    `json:"state"`
	Usage          *Usage    `json:"usage,omitempty"`
	Report         Report    `json:"report"`
}

type Delivery struct {
	// Attempt is 1-based. A missing ordinal cannot imply any recorded attempt.
	Attempt int    `json:"attempt,omitempty"`
	State   string `json:"state"`
}

type Diagnostic struct {
	Attempt   int       `json:"attempt,omitempty"`
	PolicyID  string    `json:"policy_id,omitempty"`
	Revision  string    `json:"revision,omitempty"`
	Window    string    `json:"window,omitempty"`
	Category  string    `json:"category"`
	At        time.Time `json:"at,omitzero"`
	Text      string    `json:"text,omitempty"`
	TextState string    `json:"text_state,omitempty"`
	Truncated bool      `json:"truncated,omitempty"`
}

type Request struct {
	ID               string       `json:"id"`
	StartedAt        time.Time    `json:"started_at"`
	CallerID         int64        `json:"caller_id,string,omitempty"`
	RequestProfileID int64        `json:"request_profile_id,string,omitempty"`
	ProfileRevision  string       `json:"profile_revision,omitempty"`
	Operation        string       `json:"operation,omitempty"`
	Model            string       `json:"model,omitempty"`
	ModelState       string       `json:"model_state,omitempty"`
	Authentication   string       `json:"authentication,omitempty"`
	Stage            string       `json:"stage"`
	Delivery         *Delivery    `json:"delivery,omitempty"`
	Attempts         []Attempt    `json:"attempts,omitempty"`
	Diagnostics      []Diagnostic `json:"diagnostics,omitempty"`
}

type Subtotal struct {
	Value        string `json:"value,omitempty"`
	Completeness string `json:"completeness"`
}

type UsageGroup struct {
	Semantics string              `json:"semantics"`
	Counters  map[string]Subtotal `json:"counters"`
}

type UsageViews struct {
	DeliveryState string       `json:"delivery_state"`
	Delivery      *Usage       `json:"delivery,omitempty"`
	Groups        []UsageGroup `json:"groups,omitempty"`
	Unclassified  int          `json:"unclassified,omitempty"`
	Competing     bool         `json:"competing,omitempty"`
}

func (r Request) UsageViews() UsageViews {
	views := UsageViews{DeliveryState: "unknown"}
	if r.Delivery != nil {
		views.DeliveryState = r.Delivery.State
		if r.Delivery.State != "unknown" && r.Delivery.Attempt > 0 && r.Delivery.Attempt <= len(r.Attempts) {
			views.Delivery = attemptUsage(r.Attempts[r.Delivery.Attempt-1])
		}
	}
	groups := make(map[string][]*Usage)
	for _, attempt := range r.Attempts {
		native, operation := attempt.Native, attempt.Operation
		if native == "" {
			native = attempt.Report.Native
		}
		if operation == "" {
			operation = attempt.Report.Operation
		}
		key := semantics(native, operation)
		if key == "" {
			views.Unclassified++
			continue
		}
		groups[key] = append(groups[key], attemptUsage(attempt))
	}
	views.Competing = len(groups) > 1
	keys := make([]string, 0, len(groups))
	for key := range groups {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		views.Groups = append(views.Groups, summarize(key, groups[key]))
	}
	return views
}

func semantics(native, operation string) string {
	if operation == "count_tokens" || operation == "compact" {
		if len(countFields[native]) > 0 && operation == "count_tokens" || native == "responses" && operation == "compact" {
			return native + "/" + operation
		}
		return ""
	}
	if operation != "generate" && operation != "stream_generate_content" {
		return ""
	}
	switch native {
	case "chat_completions", "responses":
		return "openai_generation"
	case "messages":
		return "anthropic_generation"
	case "gemini":
		return "gemini_generation"
	default:
		return ""
	}
}

func attemptUsage(a Attempt) *Usage {
	if a.Usage != nil {
		return a.Usage
	}
	return a.Report.Usage
}

func (a Attempt) UsageGroup() (UsageGroup, bool) {
	native, operation := a.Native, a.Operation
	if native == "" {
		native = a.Report.Native
	}
	if operation == "" {
		operation = a.Report.Operation
	}
	key := semantics(native, operation)
	if key == "" {
		return UsageGroup{}, false
	}
	return summarize(key, []*Usage{attemptUsage(a)}), true
}

func summarize(key string, usages []*Usage) UsageGroup {
	fields := make(map[string]Subtotal)
	for _, field := range summaryFields(key) {
		if field.required {
			fields[field.role] = Subtotal{}
		}
	}
	for _, usage := range usages {
		if usage == nil {
			continue
		}
		for name := range usage.Counters {
			fields[name] = Subtotal{}
		}
		for name := range usage.Unknown {
			fields[name] = Subtotal{}
		}
	}
	for name := range fields {
		sum := new(big.Int)
		known, incomplete := 0, false
		for _, usage := range usages {
			if usage == nil {
				incomplete = true
				continue
			}
			counter := usage.Counters[name]
			value, ok := new(big.Int).SetString(counter.Value, 10)
			if !ok {
				incomplete = true
				continue
			}
			sum.Add(sum, value)
			known++
			incomplete = incomplete || counter.Incomplete || usage.Unknown[name] != ""
		}
		switch {
		case known == 0:
			fields[name] = Subtotal{Completeness: "unknown"}
		case incomplete:
			fields[name] = Subtotal{Value: sum.String(), Completeness: "partial"}
		default:
			fields[name] = Subtotal{Value: sum.String(), Completeness: "complete"}
		}
	}
	return UsageGroup{Semantics: key, Counters: fields}
}

func summaryFields(key string) []countField {
	switch key {
	case "openai_generation", "responses/compact":
		return ordinaryFields["responses"]
	case "anthropic_generation":
		return ordinaryFields["messages"]
	case "gemini_generation":
		return ordinaryFields["gemini"]
	case "messages/count_tokens":
		return countFields["messages"]
	case "gemini/count_tokens":
		return countFields["gemini"]
	default:
		return nil
	}
}
