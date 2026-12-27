package web

import "azugo.io/azugo"

var securityHeaders = []struct{ name, value string }{
	{"X-Content-Type-Options", "nosniff"},
	{"Referrer-Policy", "strict-origin-when-cross-origin"},
	{"X-Frame-Options", "DENY"},
}

// SecurityHeaders is a middleware for a public-facing service. It puts on every
// answer, errors, redirects, 404 and 405 included:
//
//   - X-Content-Type-Options: nosniff
//   - Referrer-Policy: strict-origin-when-cross-origin
//   - X-Frame-Options: DENY
//
// A header the handler has set keeps its value, also on the answer that a panic
// or an error rendered further out puts in the handler's place.
//
// Take it before registering routes, with app.UsePriority. app.Use works too,
// for the routes registered after it and for the framework's own answers, but a
// request refused by a middleware registered earlier with Use (the framework's
// rate limit) never reaches it.
//
// It sends no Strict-Transport-Security, which is for the proxy that ends TLS
// to send, and no Content-Security-Policy, which depends on the pages a service
// answers.
func SecurityHeaders(next azugo.RequestHandler) azugo.RequestHandler {
	return func(ctx *azugo.Context) {
		// After the handler, because rendering an error resets the response.
		// Deferred, because a panic is rendered after this has unwound.
		defer keepSecurityHeaders(ctx)

		next(ctx)
	}
}

// keepSecurityHeaders sets each header to what the response already holds, or
// to the default where it holds none, as one that outlives the response being
// reset to render an error.
func keepSecurityHeaders(ctx *azugo.Context) {
	for _, h := range securityHeaders {
		var values []string

		for _, v := range ctx.Response().Header.PeekAll(h.name) {
			if len(v) > 0 {
				values = append(values, string(v))
			}
		}

		if len(values) == 0 {
			values = []string{h.value}
		}

		ctx.Header.SetAlways(h.name, values[0])

		for _, v := range values[1:] {
			ctx.Header.Add(h.name, v)
		}
	}
}
