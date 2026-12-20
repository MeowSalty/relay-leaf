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
	Sending              string    `json:"sending,omitempty"`
	TransportError       string    `json:"transport_error,omitempty"`
	TransportErrorDetail string    `json:"transport_error_detail,omitempty"`
	UpstreamErrorCode    string    `json:"upstream_error_code,omitempty"`
	UpstreamID           int64     `json:"upstream_id,string,omitempty"`
	CredentialID   int64     `json:"credential_id,string,omitempty"`
	Native         string    `json:"native,omitempty"`
	Version        string    `json:"version,omitempty"`
	Operation      string    `json:"operation,omitempty"`
	WireModel       string    `json:"wire_model,omitempty"`
	ReportedModel   string    `json:"reported_model,omitempty"`
	ReasoningEffort string    `json:"reasoning_effort,omitempty"`
	Status         int       `json:"status,omitempty"`
	State          string    `json:"state"`
	ResponseMode   string    `json:"response_mode,omitempty"`
	TTFBMs         *int64    `json:"ttfb_ms,omitempty"`
	TTFTMs         *int64    `json:"ttft_ms,omitempty"`
	Canceled       bool      `json:"canceled,omitempty"`
	Usage          *Usage    `json:"usage,omitempty"`
	Report         Report    `json:"report"`
}

type OutcomeCounts struct {
	Total             int `json:"total"`
	Success2xx        int `json:"success_2xx"`
	RateLimited429    int `json:"rate_limited_429"`
	Client4xx         int `json:"client_4xx"`
	ServerOrTransport int `json:"server_or_transport"`
	Canceled          int `json:"canceled"`
}

type LatencySummary struct {
	TTFBP50Ms       *int64 `json:"ttfb_p50_ms,omitempty"`
	TTFBP95Ms       *int64 `json:"ttfb_p95_ms,omitempty"`
	TTFBSamples     int    `json:"ttfb_samples"`
	TTFTP50Ms       *int64 `json:"ttft_p50_ms,omitempty"`
	TTFTP95Ms       *int64 `json:"ttft_p95_ms,omitempty"`
	TTFTSamples     int    `json:"ttft_samples"`
	DurationP50Ms   *int64 `json:"duration_p50_ms,omitempty"`
	DurationP95Ms   *int64 `json:"duration_p95_ms,omitempty"`
	DurationSamples int    `json:"duration_samples"`
}

func ClassifyAttemptOutcome(a Attempt) string {
	if a.Canceled {
		return "canceled"
	}
	if a.State == "transport_failure" {
		return "server_or_transport"
	}
	if a.Status >= 200 && a.Status < 300 {
		return "success_2xx"
	}
	if a.Status == 429 {
		return "rate_limited_429"
	}
	if a.Status >= 400 && a.Status < 500 {
		return "client_4xx"
	}
	return "server_or_transport"
}

func (o *OutcomeCounts) Add(a Attempt) {
	o.AddOutcome(ClassifyAttemptOutcome(a))
}

func (o *OutcomeCounts) AddOutcome(outcome string) {
	o.Total++
	switch outcome {
	case "canceled":
		o.Canceled++
	case "success_2xx":
		o.Success2xx++
	case "rate_limited_429":
		o.RateLimited429++
	case "client_4xx":
		o.Client4xx++
	default:
		o.ServerOrTransport++
	}
}

func (o *OutcomeCounts) Merge(other OutcomeCounts) {
	o.Total += other.Total
	o.Success2xx += other.Success2xx
	o.RateLimited429 += other.RateLimited429
	o.Client4xx += other.Client4xx
	o.ServerOrTransport += other.ServerOrTransport
	o.Canceled += other.Canceled
}

func AttemptDurationMs(a Attempt) (int64, bool) {
	if a.StartedAt.IsZero() || a.FinishedAt.IsZero() {
		return 0, false
	}
	return max(int64(0), a.FinishedAt.Sub(a.StartedAt).Milliseconds()), true
}

// Percentile computes the nearest-rank percentile p (0 < p <= 100) from samples
// without mutating the input slice. Returns nil when samples is empty.
func Percentile(samples []int64, p int) *int64 {
	n := len(samples)
	if n == 0 || p <= 0 || p > 100 {
		return nil
	}
	cp := make([]int64, n)
	copy(cp, samples)
	sort.Slice(cp, func(i, j int) bool { return cp[i] < cp[j] })
	rank := (p*n + 99) / 100
	idx := rank - 1
	if idx < 0 {
		idx = 0
	} else if idx >= n {
		idx = n - 1
	}
	v := cp[idx]
	return &v
}

func SummarizeLatency(ttfb, ttft, duration []int64) LatencySummary {
	return LatencySummary{
		TTFBP50Ms:       Percentile(ttfb, 50),
		TTFBP95Ms:       Percentile(ttfb, 95),
		TTFBSamples:     len(ttfb),
		TTFTP50Ms:       Percentile(ttft, 50),
		TTFTP95Ms:       Percentile(ttft, 95),
		TTFTSamples:     len(ttft),
		DurationP50Ms:   Percentile(duration, 50),
		DurationP95Ms:   Percentile(duration, 95),
		DurationSamples: len(duration),
	}
}

type Delivery struct {
	// Attempt is 1-based. A missing ordinal cannot imply any recorded attempt.
	Attempt int    `json:"attempt,omitempty"`
	State   string `json:"state"`
}

type Diagnostic struct {
	Source    string    `json:"source,omitempty"`
	Attempt   int       `json:"attempt,omitempty"`
	Status    int       `json:"status,omitempty"`
	ErrorCode string    `json:"error_code,omitempty"`
	OwnerKind string    `json:"owner_kind,omitempty"`
	OwnerID   string    `json:"owner_id,omitempty"`
	Position  int       `json:"position,omitempty"`
	Scope     string    `json:"scope,omitempty"`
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
	FinishedAt       time.Time    `json:"finished_at,omitzero"`
	CallerID         int64        `json:"caller_id,string,omitempty"`
	RequestProfileID int64        `json:"request_profile_id,string,omitempty"`
	ProfileRevision  string       `json:"profile_revision,omitempty"`
	Operation        string       `json:"operation,omitempty"`
	Model            string       `json:"model,omitempty"`
	ModelState       string       `json:"model_state,omitempty"`
	ReasoningEffort  string       `json:"reasoning_effort,omitempty"`
	Authentication   string       `json:"authentication,omitempty"`
	Stage            string       `json:"stage"`
	ErrorCode        string       `json:"error_code,omitempty"`
	ErrorStatus      int          `json:"error_status,omitempty"`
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
	switch native {
	case "openai":
		switch operation {
		case "responses", "chat_completions":
			return "openai_generation"
		case "responses_compact":
			return "openai/responses_compact"
		case "responses_input_tokens":
			return "openai/responses_input_tokens"
		case "embeddings":
			return "openai/embeddings"
		case "images_generations":
			return "openai/images_generations"
		case "audio_speech":
			return "openai/audio_speech"
		case "moderations":
			return "openai/moderations"
		}
	case "anthropic":
		switch operation {
		case "messages":
			return "anthropic_generation"
		case "count_tokens":
			return "anthropic/count_tokens"
		}
	case "gemini":
		switch operation {
		case "generate", "stream_generate_content":
			return "gemini_generation"
		case "count_tokens":
			return "gemini/count_tokens"
		case "embed_content", "batch_embed_contents":
			return "gemini/embeddings"
		}
	}
	return ""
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
		known, incomplete, unfinalized := 0, false, false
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
			if usage.Completeness == "unfinalized" {
				unfinalized = true
			}
		}
		switch {
		case known == 0:
			fields[name] = Subtotal{Completeness: "unknown"}
		case incomplete:
			fields[name] = Subtotal{Value: sum.String(), Completeness: "partial"}
		case unfinalized:
			fields[name] = Subtotal{Value: sum.String(), Completeness: "unfinalized"}
		default:
			fields[name] = Subtotal{Value: sum.String(), Completeness: "complete"}
		}
	}
	return UsageGroup{Semantics: key, Counters: fields}
}

func summaryFields(key string) []countField {
	switch key {
	case "openai_generation":
		return operationFields["openai/responses"]
	case "openai/responses_compact":
		return operationFields["openai/responses_compact"]
	case "openai/responses_input_tokens":
		return operationFields["openai/responses_input_tokens"]
	case "openai/embeddings":
		return operationFields["openai/embeddings"]
	case "openai/images_generations":
		return operationFields["openai/images_generations"]
	case "openai/audio_speech":
		return operationFields["openai/audio_speech"]
	case "anthropic_generation":
		return operationFields["anthropic/messages"]
	case "anthropic/count_tokens":
		return operationFields["anthropic/count_tokens"]
	case "gemini_generation":
		return operationFields["gemini/generate"]
	case "gemini/count_tokens":
		return operationFields["gemini/count_tokens"]
	case "openai/moderations", "gemini/embeddings":
		return nil
	default:
		return nil
	}
}
