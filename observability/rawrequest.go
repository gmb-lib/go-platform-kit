package observability

import "strings"

// The HTTP server and client under the framework (fasthttp) put the bytes they
// could not read into the error's text, quoted as Go quotes a string: the
// offending line, and the first and last bytes of the whole request or
// response. A request refused before it is routed is logged that way by the
// server itself, with its query, referrer, cookies and Authorization header.
//
// rawFollows are the texts after which such quoted bytes stand: the errors of
// reading headers and trailers, which wrap every error of parsing them.
var rawFollows = []string{
	"error when reading request headers: ",
	"error when reading response headers: ",
	"error when reading response trailer: ",
}

// rawQuoted are the other errors that quote what was sent. Each ends where the
// quoted text begins, and counts only when a quote does follow.
var rawQuoted = []string{
	`unsupported content-encoding: "`,
	`non-zero body for non-post request: body="`,
	`cannot write form field "`,
	`malformed MIME header: missing colon: "`,
	`malformed MIME header line: "`,
	`malformed MIME header initial line: "`,
}

// dropRawRequest replaces every quoted text that follows one of those errors'
// words. What went wrong stays, and whatever stands before it, such as the two
// addresses of a connection.
func dropRawRequest(s string) string {
	from := -1

	first := func(i int) {
		if i >= 0 && (from < 0 || i < from) {
			from = i
		}
	}

	for _, text := range rawFollows {
		if i := strings.Index(s, text); i >= 0 {
			first(i + len(text))
		}
	}

	for _, text := range rawQuoted {
		if i := strings.Index(s, text); i >= 0 {
			// From the quote itself.
			first(i + len(text) - 1)
		}
	}

	if from < 0 {
		return s
	}

	var b strings.Builder

	b.WriteString(s[:from])

	for i := from; i < len(s); i++ {
		if s[i] != '"' {
			b.WriteByte(s[i])

			continue
		}

		// To the closing quote, or to the end of a text that was cut short.
		for i++; i < len(s) && s[i] != '"'; i++ {
			if s[i] == '\\' {
				i++
			}
		}

		b.WriteString(maskValue)
	}

	return b.String()
}

// maskText is what every logged text goes through: the raw bytes of a request
// are dropped, then the values of the policy's query parameters are masked.
func (p *RedactionPolicy) maskText(s string) string {
	return p.maskQuery(dropRawRequest(s))
}
