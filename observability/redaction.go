// Package observability standardizes how every service turns on Azugo's own
// telemetry — logging (with PII/secret redaction), metrics naming, and
// OpenTelemetry tracing. It re-implements none of it: it configures and wraps
// Azugo's zap logger, the VictoriaMetrics/metrics registry, and
// azugo.io/opentelemetry so the whole fleet emits the same shapes.
package observability

import (
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"

	"azugo.io/azugo"
	"github.com/pkg/errors"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

// maskValue is the placeholder substituted for masked field values.
const maskValue = "[REDACTED]"

// RedactionPolicy decides, by log-field key, what must never reach the log sink.
// Matching is case-insensitive substring matching against the field key.
//
// - DropKeys: the whole field is omitted (credentials, secrets, document
// bytes — things that must not be stored at all).
// - MaskKeys: the field is kept but its value is replaced with "[REDACTED]"
// (free-text PII — useful to know a field was present without storing it).
//
// Redaction is applied centrally so a handler using ctx.Log() cannot
// accidentally log a token or document content.
//
// QueryParams are the names of URL query parameters whose values are masked
// wherever an address is logged: in the message of a line and in its text
// fields, so the access log's line, url.query, url.full and referrer are covered
// whichever route wrote them. The name stays, the value becomes "[REDACTED]".
// A value that is itself an address carrying one of these names (a return
// address, say) is masked whole.
//
// Limitation: field matching is by TOP-LEVEL field key only. A nested value logged
// via zap.Any / zap.Reflect (e.g. a whole attributes map) is NOT inspected —
// sensitive keys inside it bypass redaction. Do not log raw maps/structs that
// may carry secrets or PII; log individual fields, or sanitize the map first
// (the audit emitter libraries do this for their own attribute maps). The same
// holds for QueryParams: a list or a map of addresses is not looked into.
type RedactionPolicy struct {
	DropKeys []string
	MaskKeys []string
	// QueryParams are matched as whole names, whatever their case.
	QueryParams []string

	// dedupeKeys are exact field keys that are managed centrally and must appear
	// exactly once. They are dropped when re-applied via With, which neutralizes
	// the duplicate base-field set that App.ReplaceLogger re-adds (see
	// EnableRedaction). Populated by DefaultRedactionPolicy.
	dedupeKeys map[string]struct{}
}

// DefaultRedactionPolicy returns the fleet-standard policy: drop credentials,
// secrets, and document content; mask free-text PII. The lists are intentionally
// broad (substring matches) so that, e.g., "authorization", "dpop_proof", and
// "service_token" are all dropped.
func DefaultRedactionPolicy() *RedactionPolicy {
	return &RedactionPolicy{
		DropKeys: []string{
			"authorization", "dpop", "proof", "token", "secret", "password",
			"passwd", "credential", "cookie", "api_key", "apikey", "private_key",
			"privatekey", "client_secret", "session", "bearer",
			// Document content / large payloads must never be logged.
			"file_data", "filedata", "document_content", "documentcontent",
			"file_bytes", "payload", "raw_body", "rawbody",
		},
		MaskKeys: []string{
			"email", "phone", "msisdn", "personal_code", "personalcode",
			"national_id", "nationalid", "ssn", "given_name", "givenname",
			"family_name", "familyname", "full_name", "fullname", "birth",
			"dob", "address", "pii",
		},
		// What an OAuth 2.0 or OpenID Connect sign-in carries in an address, and
		// the one-time values of a sign-in page. A new parameter whose value
		// opens, continues or identifies somebody's sign-in belongs here.
		QueryParams: []string{
			"state", "code", "nonce", "code_challenge", "code_verifier", "ticket",
			"session_state", "login_hint", "id_token_hint", "logout_hint",
			"access_token", "refresh_token", "id_token", "subject_token", "token",
			"client_secret", "client_assertion", "assertion", "request",
		},
		dedupeKeys: map[string]struct{}{
			// Standard service-identity fields Azugo bakes into the base logger
			// (azugo.io/core App.loggerFields). They are centrally owned, so the
			// duplicate copy re-added by ReplaceLogger is dropped.
			"service.name":         {},
			"service.version":      {},
			"service.environment":  {},
			"host.hostname":        {},
			"container.id":         {},
			"kubernetes.namespace": {},
			"kubernetes.pod.name":  {},
			"kubernetes.pod.uid":   {},
			"kubernetes.node.name": {},
		},
	}
}

// EnableRedaction installs the redacting policy on the application logger. Every
// log line — from ctx.Log() in handlers to the framework's own logs — is then
// scrubbed before it reaches the encoder. Redaction is not optional once
// installed.
//
// It wraps the core of the current application logger and re-sets it via
// App.ReplaceLogger. Because ReplaceLogger re-adds Azugo's standard
// service-identity fields, the policy drops those (already-present) keys when
// they are re-applied, so they appear exactly once. Call this from
// platform.Setup, before any request is served.
func EnableRedaction(app *azugo.App, policy *RedactionPolicy) {
	if policy == nil {
		policy = DefaultRedactionPolicy()
	}

	redacted := app.Log().WithOptions(zap.WrapCore(func(c zapcore.Core) zapcore.Core {
		return &redactCore{Core: c, policy: policy}
	}))

	_ = app.ReplaceLogger(redacted)
}

// redactCore is a zapcore.Core decorator that scrubs fields per the policy
// before delegating to the wrapped core. It scrubs on both With (fields baked
// into the logger, e.g. context fields and ReplaceLogger's base fields) and
// Write (per-call fields), so no path bypasses redaction.
type redactCore struct {
	zapcore.Core

	policy *RedactionPolicy
}

// With scrubs the baked-in fields and returns a decorator over the wrapped
// core's With.
func (c *redactCore) With(fields []zapcore.Field) zapcore.Core {
	return &redactCore{
		Core:   c.Core.With(c.policy.scrub(fields)),
		policy: c.policy,
	}
}

// Check routes the entry through this decorator (not the wrapped core) so Write
// — and therefore redaction — is always invoked.
func (c *redactCore) Check(ent zapcore.Entry, ce *zapcore.CheckedEntry) *zapcore.CheckedEntry {
	if c.Enabled(ent.Level) {
		return ce.AddCore(ent, c)
	}

	return ce
}

// Write scrubs the message and the per-call fields before writing.
func (c *redactCore) Write(ent zapcore.Entry, fields []zapcore.Field) error {
	ent.Message = c.policy.maskQuery(ent.Message)

	return c.Core.Write(ent, c.policy.scrub(fields))
}

// scrub applies the policy to a field slice, returning a new slice with
// sensitive fields dropped or masked and centrally-owned duplicate fields
// removed.
func (p *RedactionPolicy) scrub(fields []zapcore.Field) []zapcore.Field {
	if len(fields) == 0 {
		return fields
	}

	out := make([]zapcore.Field, 0, len(fields))

	for _, f := range fields {
		if _, dup := p.dedupeKeys[f.Key]; dup {
			// Centrally-owned base field already present once on the inner core.
			continue
		}

		key := strings.ToLower(f.Key)

		switch {
		case containsAny(key, p.DropKeys):
			// Drop entirely.
			continue
		case containsAny(key, p.MaskKeys):
			out = append(out, zap.String(f.Key, maskValue))
		default:
			out = append(out, p.scrubText(f))
		}
	}

	return out
}

// scrubText masks the query values in a field that carries text. A field with
// none is answered as it came.
func (p *RedactionPolicy) scrubText(f zapcore.Field) zapcore.Field {
	var text string

	switch f.Type {
	case zapcore.StringType:
		text = f.String
	case zapcore.ByteStringType:
		b, ok := f.Interface.([]byte)
		if !ok {
			return f
		}

		text = string(b)
	case zapcore.ErrorType:
		return p.scrubError(f)
	case zapcore.StringerType:
		s, ok := f.Interface.(fmt.Stringer)
		if !ok {
			return f
		}

		if text, ok = read(s.String); !ok {
			return f
		}
	default:
		return f
	}

	// url.query and url.fragment hold the parameters without the "?" or "#"
	// that would mark them in a whole address.
	prefix := ""

	if key := strings.ToLower(f.Key); key == "url.query" || key == "url.fragment" {
		prefix = "?"
	}

	masked := p.maskQuery(prefix + text)
	if masked == prefix+text {
		return f
	}

	return zap.String(f.Key, masked[len(prefix):])
}

// read calls the Error or String method of a logged value. A method that panics,
// as one on a nil pointer does, answers false: the field is then left to zap,
// which recovers and writes what it always writes for it.
func read(method func() string) (text string, ok bool) {
	defer func() {
		if recover() != nil {
			text, ok = "", false
		}
	}()

	return method(), true
}

// scrubError masks an error field and leaves it an error, so that each encoder
// writes it in the shape it writes any other: the ECS one as error.message with
// its stack trace or causes, the others as a text with errorVerbose or
// errorCauses. An error with nothing to mask is answered as it came.
func (p *RedactionPolicy) scrubError(f zapcore.Field) zapcore.Field {
	err, ok := f.Interface.(error)
	if !ok {
		return f
	}

	masked, changed := p.maskError(err, 0)
	if changed {
		f.Interface = masked
	}

	return f
}

// maskError answers err with the query values masked in its text, its verbose
// form and its causes, and whether anything was.
func (p *RedactionPolicy) maskError(err error, depth int) (error, bool) {
	text, ok := read(err.Error)
	if !ok {
		return err, false
	}

	out := maskedError{text: p.maskQuery(text)}
	changed := out.text != text

	if group, isGroup := err.(interface{ Errors() []error }); isGroup {
		var causes []error

		for _, cause := range group.Errors() {
			if cause == nil {
				continue
			}

			// A group nested deeper than this is left out rather than walked.
			if depth >= maxDepth {
				changed = true

				continue
			}

			c, causeChanged := p.maskError(cause, depth+1)
			causes = append(causes, c)
			changed = changed || causeChanged
		}

		if !changed {
			return err, false
		}

		return maskedGroup{maskedError: out, causes: causes}, true
	}

	if _, rich := err.(fmt.Formatter); rich {
		verbose := fmt.Sprintf("%+v", err)
		out.verbose = p.maskQuery(verbose)
		changed = changed || out.verbose != verbose
	}

	if !changed {
		return err, false
	}

	if traced, hasStack := err.(interface{ StackTrace() errors.StackTrace }); hasStack {
		return maskedStackError{maskedError: out, stack: traced.StackTrace()}, true
	}

	return out, true
}

// maskedError stands for an error whose text held a value to mask.
type maskedError struct {
	text, verbose string
}

func (e maskedError) Error() string { return e.text }

// Format writes the masked verbose form for %+v, where the error had one.
func (e maskedError) Format(s fmt.State, verb rune) {
	text := e.text
	if verb == 'v' && s.Flag('+') && e.verbose != "" {
		text = e.verbose
	}

	_, _ = io.WriteString(s, text)
}

// maskedStackError keeps the stack trace, which holds code positions only.
type maskedStackError struct {
	maskedError

	stack errors.StackTrace
}

func (e maskedStackError) StackTrace() errors.StackTrace { return e.stack }

// maskedGroup keeps the causes of an error that joins several.
type maskedGroup struct {
	maskedError

	causes []error
}

func (e maskedGroup) Errors() []error { return e.causes }

// maxDepth bounds how far an address inside an address, or one encoded again, is
// followed. It also bounds the work: each level reads a value at most twice, so
// the cost stays in proportion to the length of the line, whoever wrote it.
const maxDepth = 3

// Where a name and a value end. In a line of text a value ends where the address
// does; inside a decoded value only the next parameter ends it.
const (
	nameEnd   = "=&#? \t\n\f\r\"'"
	lineEnd   = "&# \t\n\f\r\""
	nestedEnd = "&#"
)

// eachParam calls visit for each "?name=value", "&name=value" and
// "#name=value" in s, giving where the value starts and ends. It reads s once.
func eachParam(s, valueEnd string, visit func(name string, from, to int)) {
	for i := 0; i < len(s); {
		if c := s[i]; c != '?' && c != '&' && c != '#' {
			i++

			continue
		}

		eq := i + 1
		for eq < len(s) && strings.IndexByte(nameEnd, s[eq]) < 0 {
			eq++
		}

		if eq == i+1 || eq == len(s) || s[eq] != '=' {
			i = eq

			continue
		}

		to := eq + 1
		for to < len(s) && strings.IndexByte(valueEnd, s[to]) < 0 {
			to++
		}

		if to == eq+1 {
			i = to

			continue
		}

		visit(s[i+1:eq], eq+1, to)
		i = to
	}
}

// maskQuery replaces the values of the policy's query parameters in s: a line of
// the access log, a whole URL, a bare path with its query.
func (p *RedactionPolicy) maskQuery(s string) string {
	if len(p.QueryParams) == 0 || !strings.Contains(s, "=") {
		return s
	}

	var (
		b    strings.Builder
		done int
	)

	eachParam(s, lineEnd, func(name string, from, to int) {
		if p.sensitive(name) || p.holds(s[from:to], 1) {
			b.WriteString(s[done:from])
			b.WriteString(maskValue)
			done = to
		}
	})

	if done == 0 {
		return s
	}

	b.WriteString(s[done:])

	return b.String()
}

// sensitive reports whether the policy names this parameter. A server reads a
// percent-encoded name as the name it spells.
func (p *RedactionPolicy) sensitive(name string) bool {
	name = unescape(name)

	return slices.ContainsFunc(p.QueryParams, func(q string) bool { return strings.EqualFold(q, name) })
}

// holds reports whether a parameter's value is an address carrying a value to
// mask: a return address, a next page, encoded once or more. At the depth limit
// a value that still looks like it holds parameters counts as one that does.
func (p *RedactionPolicy) holds(value string, depth int) bool {
	decoded := unescape(value)
	found := false

	eachParam(decoded, nestedEnd, func(name string, from, to int) {
		switch {
		case found:
		case depth >= maxDepth, p.sensitive(name):
			found = true
		default:
			found = p.holds(decoded[from:to], depth+1)
		}
	})

	// Encoded again: decode once more and look there.
	if found || unescape(decoded) == decoded {
		return found
	}

	return depth >= maxDepth || p.holds(decoded, depth+1)
}

// unescape decodes a query component. An escape that is not valid stays as it
// is and the rest is still decoded.
func unescape(s string) string {
	if !strings.ContainsAny(s, "%+") {
		return s
	}

	b := make([]byte, 0, len(s))

	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '+':
			b = append(b, ' ')
		case c == '%' && i+2 < len(s):
			if v, err := strconv.ParseUint(s[i+1:i+3], 16, 8); err == nil {
				b = append(b, byte(v))
				i += 2
			} else {
				b = append(b, c)
			}
		default:
			b = append(b, c)
		}
	}

	return string(b)
}

// containsAny reports whether key contains any of the (lower-cased) substrings.
func containsAny(key string, subs []string) bool {
	for _, s := range subs {
		if strings.Contains(key, s) {
			return true
		}
	}

	return false
}
