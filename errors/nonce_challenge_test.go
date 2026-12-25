package errors_test

import (
	"testing"

	"azugo.io/azugo"
	corehttp "azugo.io/core/http"
	"github.com/go-quicktest/qt"
	"github.com/valyala/fasthttp"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	pkerrors "github.com/gmb-lib/go-platform-kit/errors"
)

// A DPoP nonce challenge is a step of the protocol and is logged at debug level;
// every other refusal keeps its warning. The answer decides, so each case is a
// route that writes one, asked over HTTP.
func TestHandler_LogsANonceChallengeAtDebug(t *testing.T) {
	const (
		challenge = `DPoP error="use_dpop_nonce"`
		badProof  = `DPoP error="invalid_dpop_proof"`
	)

	cases := []struct {
		name, nonce, authenticate string
		status                    int
		level                     zapcore.Level
		message                   string
	}{
		{"challenge", "n-1", challenge, 401, zapcore.DebugLevel, "dpop nonce challenge"},
		{"challenge as a 400", "n-1", challenge, 400, zapcore.DebugLevel, "dpop nonce challenge"},
		{"refused proof", "", badProof, 401, zapcore.WarnLevel, "request error"},
		{"refused proof beside a nonce", "n-1", badProof, 401, zapcore.WarnLevel, "request error"},
		{"no nonce to repeat with", "", challenge, 401, zapcore.WarnLevel, "request error"},
		{"refusal without headers", "", "", 401, zapcore.WarnLevel, "request error"},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			core, logs := observer.New(zapcore.DebugLevel)

			app := azugo.NewTestApp()
			app.AppName = "document-svc"
			app.RouterOptions().ErrorHandler = pkerrors.Handler(app.AppName, false, nil)

			app.Get("/door", func(ctx *azugo.Context) {
				if c.nonce != "" {
					ctx.Header.SetAlways("DPoP-Nonce", c.nonce)
				}

				if c.authenticate != "" {
					ctx.Header.SetAlways("WWW-Authenticate", c.authenticate)
				}

				if c.status == fasthttp.StatusBadRequest {
					ctx.Error(pkerrors.NewProblem("err:request:unauthorized", pkerrors.WithStatus(c.status)))

					return
				}

				ctx.Error(corehttp.UnauthorizedError{})
			})
			app.Start(t)

			defer app.Stop()

			// The test app sets its own logger when it starts.
			qt.Assert(t, qt.IsNil(app.ReplaceLogger(zap.New(core))))

			resp, err := app.TestClient().Get("/door")
			qt.Assert(t, qt.IsNil(err))

			defer fasthttp.ReleaseResponse(resp)

			qt.Check(t, qt.Equals(resp.StatusCode(), c.status))
			qt.Check(t, qt.Equals(string(resp.Header.Peek("DPoP-Nonce")), c.nonce))
			qt.Check(t, qt.Equals(string(resp.Header.Peek("WWW-Authenticate")), c.authenticate))

			lines := logs.FilterField(zap.String("error.code", "err:request:unauthorized")).All()
			qt.Assert(t, qt.HasLen(lines, 1))
			qt.Check(t, qt.Equals(lines[0].Level, c.level))
			qt.Check(t, qt.Equals(lines[0].Message, c.message))
		})
	}
}
