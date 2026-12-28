package main

import (
	"encoding/json"
	"sort"
)

type bucket struct {
	Provider     string `json:"provider,omitempty"`
	Target       string `json:"target,omitempty"`
	Passed       int    `json:"passed"`
	Failed       int    `json:"failed"`
	LastPass     string `json:"lastPassAt,omitempty"`
	LastFail     string `json:"lastFailAt,omitempty"`
	Unattributed bool   `json:"overflow,omitempty"`
}
type dayRollup struct {
	health map[[2]string]bucket
	other  bucket
	errors map[string]int
}

func (d *dayRollup) add(b bucket) {
	if d.health == nil {
		d.health = map[[2]string]bucket{}
	}
	k := [2]string{b.Provider, b.Target}
	p, found := d.health[k]
	other := b.Unattributed || len(k[0])+len(k[1]) > 512 || (!found && len(d.health) >= 24)
	if other {
		p = d.other
		p.Unattributed = true
	} else {
		p.Provider = b.Provider
		p.Target = b.Target
	}
	p.Passed += b.Passed
	p.Failed += b.Failed
	if p.LastPass < b.LastPass {
		p.LastPass = b.LastPass
	}
	if p.LastFail < b.LastFail {
		p.LastFail = b.LastFail
	}
	if other {
		d.other = p
	} else {
		d.health[k] = p
	}
}
func (d *dayRollup) ingest(r row) {
	switch r.Kind {
	case "health":
		p, _ := r.Data["provider"].(string)
		t, _ := r.Data["target"].(string)
		b := bucket{Provider: p, Target: t}
		if r.Data["success"] == true {
			b.Passed = 1
			b.LastPass = r.At
		} else {
			b.Failed = 1
			b.LastFail = r.At
		}
		d.add(b)
	case "coverage":
		if r.Data["state"] == "error" || r.Data["state"] == "partial" || r.Data["state"] == "unknown" {
			k, _ := r.Data["stream"].(string)
			why, _ := r.Data["reason"].(string)
			if d.errors == nil {
				d.errors = map[string]int{}
			}
			d.errors[k+":"+why]++
		}
	case "summary":
		var bs []bucket
		_ = json.Unmarshal(encoded(r.Data["healthResults"]), &bs)
		for _, b := range bs {
			d.add(b)
		}
		var errs map[string]int
		_ = json.Unmarshal(encoded(r.Data["coverageIssues"]), &errs)
		if len(errs) > 0 && d.errors == nil {
			d.errors = map[string]int{}
		}
		for k, v := range errs {
			d.errors[k] += v
		}
	}
}
func (d *dayRollup) finish(data Data) {
	if len(d.health) > 0 || d.other.Unattributed {
		bs := make([]bucket, 0, len(d.health)+1)
		for _, v := range d.health {
			bs = append(bs, v)
		}
		sort.Slice(bs, func(i, j int) bool {
			if bs[i].Provider == bs[j].Provider {
				return bs[i].Target < bs[j].Target
			}
			return bs[i].Provider < bs[j].Provider
		})
		if d.other.Unattributed {
			bs = append(bs, d.other)
		}
		data["healthResults"] = bs
	}
	if len(d.errors) > 0 {
		data["coverageIssues"] = d.errors
	}
}
func important(v row) bool {
	switch v.Kind {
	case "operation", "provider", "group":
		return true
	case "coverage":
		return v.Data["state"] == "error" || v.Data["state"] == "partial" || v.Data["state"] == "unknown"
	}
	return false
}
