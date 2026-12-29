package recorder

import (
	"regexp"
	"strings"
)

// Only redact *explicit* credential values; hostnames, process paths, IPs, provider
// names and long random-looking node labels are legitimate local evidence.
var assignedSecret = regexp.MustCompile("(?i)(\\b(?:access[_-]?token|refresh[_-]?token|api[_-]?key|password|passwd|secret|token|authorization|signature)\\s*[:=]\\s*)([^\\s&;,]+)")
var authScheme = regexp.MustCompile(`(?i)(\b(?:proxy-)?authorization\s*[:=]\s*)(?:bearer|basic|token|digest)\s+[^\s,;&]+`)
var httpUser = regexp.MustCompile("(?i)(https?://)[^\\s/@]+@")

func redactString(s string, secrets []string) string {
	for _, secret := range secrets {
		if secret != "" && len(secret) >= 4 && strings.Contains(s, secret) {
			s = strings.ReplaceAll(s, secret, "[credential]")
		}
	}
	s = authScheme.ReplaceAllString(s, "${1}[credential]")
	s = httpUser.ReplaceAllString(s, "${1}")
	return assignedSecret.ReplaceAllString(s, "${1}[credential]")
}
func redact(v any, secrets []string) any {
	switch a := v.(type) {
	case string:
		return redactString(a, secrets)
	case []string:
		r := make([]string, len(a))
		for i, s := range a {
			r[i] = redactString(s, secrets)
		}
		return r
	case Data:
		r := Data{}
		for k, val := range a {
			r[k] = redact(val, secrets)
		}
		return r
	case *selection:
		b := *a
		if b.Now != nil {
			s := redactString(*b.Now, secrets)
			b.Now = &s
		}
		if b.Fixed != nil {
			s := redactString(*b.Fixed, secrets)
			b.Fixed = &s
		}
		return &b
	}
	return v
}
