package main

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"unicode"
)

const dnsHelp = `zashboard dns query NAME [--type A|AAAA|CAA|CNAME|HTTPS|MX|NAPTR|NS|PTR|SOA|SRV|SVCB|TXT|ANY|DNSKEY|DS|TLSA|RRSIG]

Ask the selected Controller resolver once. Use ASCII/punycode for domain names. Reports DNS status separately from transport success.`

var dnsTypes = map[string]uint16{
	"A": 1, "NS": 2, "CNAME": 5, "SOA": 6, "PTR": 12, "MX": 15, "TXT": 16,
	"AAAA": 28, "SRV": 33, "NAPTR": 35, "DS": 43, "RRSIG": 46, "DNSKEY": 48,
	"TLSA": 52, "SVCB": 64, "HTTPS": 65, "ANY": 255, "CAA": 257,
}
var dnsLabel = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_-]{0,62}$`)

type dnsResponse struct {
	Status     *int          `json:"Status"`
	Question   []dnsQuestion `json:"Question"`
	Answer     []dnsRecord   `json:"Answer,omitempty"`
	Authority  []dnsRecord   `json:"Authority,omitempty"`
	Additional []dnsRecord   `json:"Additional,omitempty"`
	TC         bool          `json:"TC"`
	RD         bool          `json:"RD"`
	RA         bool          `json:"RA"`
	AD         bool          `json:"AD"`
	CD         bool          `json:"CD"`
}
type dnsQuestion struct {
	Name   string `json:"Name"`
	Qtype  uint16 `json:"Qtype"`
	Qclass uint16 `json:"Qclass"`
}
type dnsRecord struct {
	Name string `json:"name"`
	Type uint16 `json:"type"`
	TTL  uint32 `json:"TTL"`
	Data string `json:"data"`
}

func (a *application) dnsCommand(ctx context.Context, args []string) result {
	const op = "dns query"
	if len(args) < 2 || args[0] != "query" {
		return invalid(op, dnsHelp)
	}
	name := args[1]
	bare := strings.TrimSuffix(name, ".")
	if name != "." {
		if len(bare) == 0 || len(bare) > 253 {
			return invalid(op, "Use a valid DNS name (ASCII or punycode)")
		}
		for _, label := range strings.Split(bare, ".") {
			if !dnsLabel.MatchString(label) {
				return invalid(op, "Use a valid DNS name (ASCII or punycode)")
			}
		}
	}
	flags := commandFlags(op)
	t := flags.String("type", "A", "")
	if flags.Parse(args[2:]) != nil || flags.NArg() != 0 {
		return invalid(op, dnsHelp)
	}
	kind := strings.ToUpper(*t)
	typeCode, ok := dnsTypes[kind]
	if !ok {
		return invalid(op, "Unsupported query type; see zashboard dns --help")
	}
	p, c, e := a.target(ctx)
	if e != nil {
		return failed(op, p.ID, e)
	}
	defer c.http.CloseIdleConnections()
	if c.token != "" && strings.Contains(name, c.token) {
		return invalid(op, "A DNS name cannot contain the Controller credential")
	}
	var reply dnsResponse
	query := url.Values{"name": {name}, "type": {kind}}
	if e = c.request(ctx, http.MethodGet, []string{"dns", "query"}, query, nil, &reply); e != nil {
		return maintenanceError(op, p.ID, e)
	}
	if reply.Status == nil || *reply.Status < 0 || *reply.Status > 4095 || len(reply.Question) != 1 ||
		reply.Question[0].Qclass != 1 || reply.Question[0].Qtype != typeCode ||
		!strings.EqualFold(strings.TrimSuffix(reply.Question[0].Name, "."), bare) {
		return failed(op, p.ID, unknown("invalid_dns_response", "Controller response did not contain the expected DNS question and response code"))
	}
	reply.Question[0].Name = bare + "."
	clean := func(s string) string {
		if c.token != "" {
			s = strings.ReplaceAll(s, c.token, "[redacted]")
		}
		return strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return '�'
			}
			return r
		}, s)
	}
	for _, list := range [][]dnsRecord{reply.Answer, reply.Authority, reply.Additional} {
		for i := range list {
			list[i].Name, list[i].Data = clean(list[i].Name), clean(list[i].Data)
		}
	}
	lines := []string{fmt.Sprintf("%s %s: DNS status %d, %d answer(s)", name, kind, *reply.Status, len(reply.Answer))}
	for _, rr := range reply.Answer {
		lines = append(lines, fmt.Sprintf("%s %d TYPE%d %s", rr.Name, rr.TTL, rr.Type, rr.Data))
	}
	r := verified(op, p.ID, reply, strings.Join(lines, "\n"))
	r.Evidence = []readEvidence{{"GET", "/dns/query", "verified"}}
	return r
}
