package platform

import (
	"strings"

	"azugo.io/azugo"
)

// withoutQueryInRequestLog keeps the query of every request out of the request
// log, and the query and fragment of its referrer with it. A query carries what
// a person typed or whom they asked about, and neither is for a log.
//
// The framework's request logger wraps every handler (a route's, a redirect, a
// 404, a 405) and reads the request only after the handler has answered. This
// middleware sits inside it and cuts the request then, so the line is written as
// ever, with its method, path, status and duration, and with no query to write
// into its message, url.full, url.query or url.fragment. The handler has had the
// request whole, a redirect has built its address before this runs, and a span
// is made from the path alone.
//
// The cut is deferred, so it is made for a panic recovered further out too.
// Anything that runs after the handler (a stream writer, a hijack handler, a
// goroutine kept by it) reads the query before the handler returns.
func withoutQueryInRequestLog(next azugo.RequestHandler) azugo.RequestHandler {
	return func(ctx *azugo.Context) {
		defer cutQuery(ctx)

		next(ctx)
	}
}

// cutQuery removes from the request what the request log must not hold. What
// follows a "#" in a request's target can hold a query as well, so it goes too.
func cutQuery(ctx *azugo.Context) {
	uri := ctx.Request().URI()
	uri.SetQueryString("")
	uri.SetHash("")

	header := &ctx.Request().Header

	referer := string(header.Referer())
	if i := strings.IndexAny(referer, "?#"); i >= 0 {
		header.SetReferer(referer[:i])
	}
}
