package observability

import (
	"bytes"
	"errors"
	"net/url"
	"strings"
	"testing"

	"github.com/go-quicktest/qt"
	pkgerrors "github.com/pkg/errors"
	"go.elastic.co/ecszap"
	"go.uber.org/multierr"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

// encodedLine writes one line through the redaction into the encoder of a log
// format the framework offers, and answers it decoded.
func encodedLine(t *testing.T, ecs bool, field zap.Field) map[string]any {
	t.Helper()

	buf := &bytes.Buffer{}
	sink := zapcore.AddSync(buf)

	core := zapcore.NewCore(zapcore.NewJSONEncoder(zap.NewProductionEncoderConfig()), sink, zapcore.DebugLevel)
	if ecs {
		core = ecszap.NewCore(ecszap.NewDefaultEncoderConfig(), sink, zapcore.DebugLevel)
	}

	zap.New(&redactCore{Core: core, policy: DefaultRedactionPolicy()}).Warn("line", field)

	qt.Check(t, qt.Not(qt.StringContains(buf.String(), "secret-")))

	return logLine(t, buf)
}

// A masked error is written in the shape any other error has: error.message in
// the ECS format, a text in the others, with the stack or the causes beside it.
func TestRedaction_MaskedErrorKeepsItsShape(t *testing.T) {
	const (
		text   = `Get "https://idp.example/a?code=secret-one": timeout`
		masked = `Get "https://idp.example/a?code=[REDACTED]": timeout`
	)

	plain := errors.New(text)

	ecs := encodedLine(t, true, zap.Error(plain))
	qt.Check(t, qt.DeepEquals(ecs["error"], any(map[string]any{"message": masked})))

	js := encodedLine(t, false, zap.Error(plain))
	qt.Check(t, qt.Equals(str(js["error"]), masked))
	qt.Check(t, qt.IsNil(js["errorVerbose"]))

	named := encodedLine(t, false, zap.NamedError("cause", plain))
	qt.Check(t, qt.Equals(str(named["cause"]), masked))

	traced := pkgerrors.New(text)

	ecs = encodedLine(t, true, zap.Error(traced))
	object, _ := ecs["error"].(map[string]any)
	qt.Check(t, qt.Equals(str(object["message"]), masked))
	qt.Check(t, qt.StringContains(str(object["stack_trace"]), "redaction_fields_test.go"))

	js = encodedLine(t, false, zap.Error(traced))
	qt.Check(t, qt.Equals(str(js["error"]), masked))
	qt.Check(t, qt.StringContains(str(js["errorVerbose"]), "redaction_fields_test.go"))
	qt.Check(t, qt.StringContains(str(js["errorVerbose"]), "code=[REDACTED]"))

	group := multierr.Append(plain, errors.New("state of /b?state=secret-two"))

	ecs = encodedLine(t, true, zap.Error(group))
	object, _ = ecs["error"].(map[string]any)
	causes, _ := object["cause"].([]any)
	qt.Check(t, qt.HasLen(causes, 2))

	js = encodedLine(t, false, zap.Error(group))
	causes, _ = js["errorCauses"].([]any)
	qt.Check(t, qt.HasLen(causes, 2))
}

// A nil pointer behind an error or a Stringer is written as zap writes it.
func TestRedaction_NilPointerValues(t *testing.T) {
	line := encodedLine(t, false, zap.Stringer("link", (*url.URL)(nil)))
	qt.Check(t, qt.Equals(str(line["link"]), "<nil>"))

	line = encodedLine(t, false, zap.Error((*url.Error)(nil)))
	qt.Check(t, qt.Equals(str(line["error"]), "<nil>"))
}

// An address inside a value is found when one of its escapes is bad and when it
// is encoded more than once; past the depth limit it is masked whole.
func TestRedaction_NestedAddresses(t *testing.T) {
	p := DefaultRedactionPolicy()
	inner := "/a?state=secret-next"
	once := url.QueryEscape(inner)
	twice := url.QueryEscape(once)

	for _, value := range []string{
		once + "%zz",
		once + "%",
		"%zz" + once,
		twice,
		url.QueryEscape(twice),
		url.QueryEscape(url.QueryEscape(url.QueryEscape(twice))),
		url.QueryEscape("/b?next=" + once),
		url.QueryEscape("/c?next=" + url.QueryEscape("/b?next="+url.QueryEscape("/d?next="+url.QueryEscape("/e?x=1")))),
		"%2Fa%3Fst%61te%3Dsecret-name",
		"%2Fa%3Fstate%3D%22secret-quoted",
	} {
		got := p.maskQuery("/authorize?next=" + value + "&lang=lv")
		qt.Check(t, qt.Equals(got, "/authorize?next=[REDACTED]&lang=lv"), qt.Commentf("%s", value))
	}

	for _, value := range []string{
		url.QueryEscape("https://app.example/cb?page=2"),
		url.QueryEscape(url.QueryEscape("https://app.example/cb?page=2")),
		"100%+sure",
		strings.Repeat("%", 8),
	} {
		line := "/authorize?next=" + value
		qt.Check(t, qt.Equals(p.maskQuery(line), line))
	}
}
