// Package cardtext shapes text that leaves the machine on a Live Activity or
// in a notification: values that look like credentials masked, whitespace
// collapsed, and long text cut. The agent hooks and pushward run share it.
package cardtext

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

// Masked replaces a value Mask takes out.
const Masked = "***"

// The first and last line of a PEM private key.
const (
	keyBegin = `-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----`
	keyEnd   = `-----END [A-Z0-9 ]*PRIVATE KEY-----`
)

// Cut shortens s to at most n runes, ending in "..." when it had to cut.
func Cut(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	if n <= 3 {
		return string(r[:n])
	}
	return string(r[:n-3]) + "..."
}

// CutMiddle shortens s to at most n runes by taking out its middle, about a
// third of the room going to the end, so the tail of a command (a `| sh`,
// say) still shows next to Allow.
func CutMiddle(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	if n <= 3 {
		return string(r[:n])
	}
	tail := (n - 3) / 3
	return string(r[:n-3-tail]) + "..." + string(r[len(r)-tail:])
}

// OneLine collapses every run of whitespace, newlines included, to a space.
func OneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

var (
	// Tokens known by their prefix, whole: PushWard, GitHub, GitLab,
	// OpenAI, Slack and AWS keys, Google access tokens and Vault tokens. A
	// console session (hls_) is base62 only, which ffmpeg's
	// -hls_segment_filename and the like are not.
	prefixedToken = regexp.MustCompile(`\b(?:(?:hlk_|hla_|hlw_|ghp_|gho_|ghs_|github_pat_|glpat-|sk-|xoxb-|xoxp-|AKIA)[A-Za-z0-9_-]{8,}|hls_[A-Za-z0-9]{20,}|(?:ya29|hv[sbr])\.[A-Za-z0-9_.-]{20,})`)
	// A JSON Web Token (kubectl create token, an OIDC id token): a header
	// and a payload, each base64url JSON, and a signature.
	jwt = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]*`)
	// A secret's name and its value in two columns, as vault token create
	// and the like print them: the name first on its line, two spaces or a
	// tab, and a value with a key's length.
	tableValue = regexp.MustCompile(`(?im)^(\s*[A-Za-z0-9_-]*(?:token|secret|password|passwd|api_key|api-key|apikey|auth)[A-Za-z0-9_-]*(?:  +|\t+))([^\s"']{16,})\s*$`)
	// Bearer or Basic and its credentials.
	authScheme = regexp.MustCompile(`(?i)\b(bearer|basic)(\s+)([A-Za-z0-9._~+/=-]{8,})`)
	// An Authorization header with any scheme (Token, Bot, Digest...): the
	// scheme stays, what follows it goes.
	authHeader = regexp.MustCompile(`(?i)(authorization["']?\s*[:=]\s*["']?)((?:[A-Za-z][A-Za-z0-9_-]*\s+)?)([^\s"']+)`)
	// The password of scheme://user:pass@host.
	urlPassword = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://[^\s:/@]*:)[^\s@/]+@`)
	// NAME=value, name: value, "name": "value", --name=value.
	namedValue = regexp.MustCompile(`(?i)([A-Za-z0-9_-]*(?:token|secret|password|passwd|api_key|api-key|apikey|auth)[A-Za-z0-9_-]*)(["']?\s*[:=]\s*)("(?:[^"\\]|\\.)*"|"[^"]*"|'[^']*'|[^\s"',;&|)}\]]+)`)
	// --name value; the dash starts a word, so multi-token is not a flag.
	flagValue = regexp.MustCompile(`(?i)\B(--?[A-Za-z0-9_-]*(?:token|secret|password|passwd|api_key|api-key|apikey|auth)[A-Za-z0-9_-]*)(\s+)("(?:[^"\\]|\\.)*"|"[^"]*"|'[^']*'|[^\s"'<>|&;-][^\s"'<>|&;]*)`)
	// aws configure set aws_secret_access_key <value>: the name is a bare
	// word, and the value has a key's alphabet and length, not a path's.
	awsPair = regexp.MustCompile(`(?i)\b(aws_secret_access_key|aws_session_token)(\s+)("[A-Za-z0-9/+=]{16,}"|'[A-Za-z0-9/+=]{16,}'|[A-Za-z0-9/+=]{16,})`)
	// What follows the colon of curl's -u or --user, up to the end of
	// that command; docker run -u with a uid and gid is not curl's.
	userPassword = regexp.MustCompile(`\b((?:curl|wget)\b[^|;&\n]*?\s(?:-u\s*|--user(?:\s+|=))["']?[^\s:"']*:)([^\s"'$;&|<>()\x60][^\s"';&|<>()\x60]*)`)
	// The body of a PEM private key: base64 lines (or a literal \n between
	// them) to its END line or, cut short, the base64 runs that follow.
	// Anything else in between, a command say, stops it and stays readable.
	pemKey = regexp.MustCompile(`(` + keyBegin + `)(?:(?:[A-Za-z0-9+/=\s]|\\n)*?(` + keyEnd + `)|(?:\s|\\n)*[A-Za-z0-9+/=]{16,}(?:(?:\s|\\n)+[A-Za-z0-9+/=]{16,})*)`)
	// KeyLines' view of a key: its BEGIN and END lines, and a line of its
	// body, base64 or a header of the old encrypted format (Proc-Type:).
	keyBeginLine = regexp.MustCompile(keyBegin)
	keyEndLine   = regexp.MustCompile(keyEnd)
	keyBodyLine  = regexp.MustCompile(`^(?:[A-Za-z0-9+/=]+|(?:Proc-Type|DEK-Info): .*)$`)
	// author, authors, authorship and authority are names, not credentials.
	authorWord = regexp.MustCompile(`(?i)author(?:s|ship|ity|ities)?(?:[^a-z]|$)`)
	secretWord = regexp.MustCompile(`(?i)token|secret|password|passwd|api_key|api-key|apikey|auth`)
)

// Mask replaces the values that look like credentials in text bound for the
// card or a notification with ***. It is a net for the obvious ones, not a
// guarantee.
func Mask(s string) string {
	s = pemKey.ReplaceAllString(s, "${1}\n"+Masked+"\n${2}")
	s = prefixedToken.ReplaceAllString(s, Masked)
	s = jwt.ReplaceAllString(s, Masked)
	s = tableValue.ReplaceAllStringFunc(s, func(m string) string {
		p := tableValue.FindStringSubmatch(m)
		if !secretWord.MatchString(authorWord.ReplaceAllString(p[1], "")) || !keyLike(p[2]) {
			return m
		}
		return p[1] + Masked
	})
	s = authScheme.ReplaceAllStringFunc(s, func(m string) string {
		p := authScheme.FindStringSubmatch(m)
		if !credentialLike(p[3]) {
			return m
		}
		return p[1] + p[2] + Masked
	})
	s = urlPassword.ReplaceAllString(s, "${1}"+Masked+"@")
	s = userPassword.ReplaceAllString(s, "${1}"+Masked)
	s = authHeader.ReplaceAllStringFunc(s, func(m string) string {
		p := authHeader.FindStringSubmatch(m)
		if strings.HasPrefix(p[3], Masked) {
			return m
		}
		return p[1] + p[2] + Masked
	})
	for _, re := range []*regexp.Regexp{namedValue, flagValue, awsPair} {
		s = re.ReplaceAllStringFunc(s, func(m string) string {
			p := re.FindStringSubmatch(m)
			name, sep, value := p[1], p[2], p[3]
			quote := ""
			if len(value) >= 2 && (value[0] == '"' || value[0] == '\'') {
				quote, value = value[:1], value[1:len(value)-1]
			}
			switch {
			case !secretWord.MatchString(authorWord.ReplaceAllString(name, "")),
				value == "", strings.HasPrefix(value, Masked),
				// An Authorization header, masked above.
				re == namedValue && strings.HasSuffix(strings.ToLower(name), "authorization"),
				// A scheme whose credentials were masked above.
				strings.EqualFold(value, "bearer"), strings.EqualFold(value, "basic"):
				return m
			}
			return name + sep + quote + Masked + quote
		})
	}
	return s
}

// keyLike tells a key from a word or a path in a table's value column: it
// has letters and digits, and no slash.
func keyLike(s string) bool {
	return strings.ContainsAny(s, "0123456789") && strings.ContainsAny(strings.ToLower(s), "abcdefghijklmnopqrstuvwxyz") && !strings.Contains(s, "/")
}

// credentialLike tells credentials after Bearer or Basic from words: they
// have a digit or a symbol, or a capital past the first letter.
func credentialLike(s string) bool {
	return strings.ContainsAny(s, "0123456789+/=._~-") || strings.ToLower(s[1:]) != s[1:]
}

// KeyLines follows text that comes one line at a time, a command's output
// say, and masks the body of a PEM private key in it. Mask needs the BEGIN
// line and the body in one string; a line of base64 on its own is nothing it
// can tell from other text. The zero value is ready to use.
type KeyLines struct{ inKey bool }

// Line returns line, or Masked for a line of a private key's body: one after
// a BEGIN ... PRIVATE KEY line, up to its END line or, for a key cut short,
// the first line that is not part of a key.
func (k *KeyLines) Line(line string) string {
	t := strings.TrimSpace(line)
	if k.inKey {
		switch {
		case t == "":
			return line
		case keyEndLine.MatchString(t):
			k.inKey = false
			return line
		case keyBodyLine.MatchString(t):
			return Masked
		}
		k.inKey = false
	}
	if keyBeginLine.MatchString(t) && !keyEndLine.MatchString(t) {
		k.inKey = true
	}
	return line
}

// InKey reports whether the lines so far stopped inside a key's body, which
// makes a line still being written part of it.
func (k *KeyLines) InKey() bool { return k.inKey }
