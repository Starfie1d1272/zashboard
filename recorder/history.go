package main

import (
	"bufio"
	"bytes"
	"container/heap"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

type Data = map[string]any
type Event struct {
	ID       string `json:"id"`
	Backend  string `json:"backendId"`
	Kind     string `json:"kind"`
	At       string `json:"at"`
	Observed string `json:"observedAt"`
	Source   string `json:"source"`
	Data     Data   `json:"data"`
	Key      string `json:"-"`
}
type row struct {
	Event
	Key string `json:"key,omitempty"`
}
type stream struct {
	State  string `json:"state"`
	At     string `json:"at,omitempty"`
	Reason string `json:"reason,omitempty"`
}
type history struct {
	sync.Mutex
	id, path      string
	budget, size  int64
	rows          []row
	last          map[string]row
	ids           map[string]row
	streams       map[string]stream
	pollAt, day   string
	oldestDropped string
	healthFloor   string
	storageError  bool
	secrets       []string
}

func digest(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:12]) }
func encoded(v any) []byte   { b, _ := json.Marshal(v); return b }
func openHistory(dir string, b Backend, max int64) (*history, error) {
	if e := os.MkdirAll(dir, 0700); e != nil {
		return nil, e
	}
	if b.URL != "" { // A reused config ID must never expose another controller's old journal.
		marker := filepath.Join(dir, b.ID+".authority")
		f, err := os.OpenFile(marker, os.O_EXCL|os.O_CREATE|os.O_WRONLY, 0600)
		if err == nil {
			_, we := f.WriteString(b.URL)
			ce := f.Close()
			if we != nil {
				return nil, we
			}
			if ce != nil {
				return nil, ce
			}
		} else if os.IsExist(err) {
			raw, re := os.ReadFile(marker)
			if re != nil {
				return nil, re
			}
			if string(raw) != b.URL {
				return nil, errors.New("journal authority changed: use a new stable ID or explicitly migrate the offline archive")
			}
		} else {
			return nil, err
		}
	}
	h := &history{id: b.ID, path: filepath.Join(dir, b.ID+".jsonl"), budget: max, secrets: []string{b.Secret, b.Read, b.Receipt}}
	h.index()
	f, e := os.Open(h.path)
	if os.IsNotExist(e) {
		return h, nil
	}
	if e != nil {
		return nil, e
	}
	defer f.Close()
	st, e := f.Stat()
	if e != nil {
		return nil, e
	}
	h.size = st.Size()
	if h.size > 2*max+(4<<20) {
		return nil, errors.New("journal exceeds safety ceiling; restore from backup or increase budget")
	}
	r := bufio.NewReader(f)
	var good int64
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			if err != io.EOF {
				return nil, err
			}
			if len(line) > 0 {
				if e = os.Truncate(h.path, good); e != nil {
					return nil, e
				}
				h.size = good
			}
			break
		}
		var v row
		if e = json.Unmarshal(line, &v); e != nil || v.Backend != b.ID || len(v.Observed) < 10 || v.ID == "" {
			return nil, errors.New("invalid journal record")
		}
		h.rows = append(h.rows, v)
		h.track(v)
		good += int64(len(line))
	}
	return h, nil
}
func (h *history) index() {
	h.last = map[string]row{}
	h.ids = map[string]row{}
	h.streams = map[string]stream{}
	for _, r := range h.rows {
		h.track(r)
	}
}
func (h *history) track(r row) {
	h.ids[r.ID] = r
	if r.Key != "" {
		h.last[r.Key] = r
	}
	if r.Kind == "coverage" {
		s, _ := r.Data["stream"].(string)
		state, _ := r.Data["state"].(string)
		reason, _ := r.Data["reason"].(string)
		h.streams[s] = stream{state, r.Observed, reason}
	}
	if r.Kind == "summary" {
		if t, _ := r.Data["healthDroppedThrough"].(string); t > h.healthFloor {
			h.healthFloor = t
		}
		if end, _ := r.Data["detailDroppedThrough"].(string); end > h.oldestDropped {
			h.oldestDropped = end
		}
	}
}
func (h *history) event(kind, at, observed, key string, d Data) row {
	if at == "" {
		at = observed
	}
	source := "controller-sample"
	if kind == "coverage" || kind == "summary" {
		source = "recorder"
	}
	d = redact(d, h.secrets).(Data)
	if key != "" {
		key = "k:" + digest(key)
	}
	id := digest(h.id + "|" + kind + "|" + key + "|" + at + "|" + string(encoded(d)))
	return row{Event: Event{ID: id, Backend: h.id, Kind: kind, At: at, Observed: observed, Source: source, Data: d}, Key: key}
}
func (h *history) commit(out []row, ts string) error { // caller holds lock. Inspect disk failures, never claim a stored event before the write.
	var buf bytes.Buffer
	var batch []row
	dropped := map[string]int{}
	seen := map[string]bool{}
	for _, v := range out {
		prev, exists := h.ids[v.ID]
		if seen[v.ID] || (exists && (v.Kind != "operation" || bytes.Equal(encoded(prev.Data), encoded(v.Data)))) {
			continue
		}
		if len(encoded(v)) > int(h.budget/3) {
			dropped[v.Kind]++
			if v.Kind == "provider" {
				name, _ := v.Data["provider"].(string)
				if len(name) < 1024 {
					m := h.event("provider", v.At, v.Observed, "provider:"+name, Data{"provider": name, "present": true, "membershipIncomplete": true})
					batch = append(batch, m)
					buf.Write(encoded(m))
					buf.WriteByte('\n')
				}
			}
			continue
		}
		seen[v.ID] = true
		batch = append(batch, v)
		buf.Write(encoded(v))
		buf.WriteByte('\n')
	}
	if len(dropped) > 0 {
		v := h.event("coverage", ts, ts, "coverage:journal", Data{"stream": "journal", "state": "partial", "reason": "record_size_limit", "omittedObservations": dropped})
		batch = append(batch, v)
		buf.Write(encoded(v))
		buf.WriteByte('\n')
	}
	if len(batch) == 0 && h.day == ts[:10] {
		return nil
	}
	if h.size+int64(buf.Len()) > h.budget || h.day != ts[:10] {
		return h.compact(batch, ts)
	}
	f, e := os.OpenFile(h.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if e != nil {
		return e
	}
	_, e = f.Write(buf.Bytes())
	ce := f.Close()
	if e != nil {
		return e
	}
	if ce != nil {
		return ce
	}
	h.size += int64(buf.Len())
	for _, v := range batch {
		h.rows = append(h.rows, v)
		h.track(v)
	}
	return nil
}
func (h *history) compact(batch []row, ts string) error {
	all := append(append([]row{}, h.rows...), batch...)
	t, _ := time.Parse(time.RFC3339Nano, ts)
	detail := timestamp(t.Add(-7 * 24 * time.Hour))
	summaryCut := timestamp(t.Add(-90 * 24 * time.Hour))
	type agg struct {
		dayRollup
		healthThrough string
		count         int
		through       string
		counts        map[string]int
	}
	sums := map[string]*agg{}
	// Protect sparse action, membership and failure evidence before noisy traffic.
	pinned := map[string]int64{}
	reserve := int64(0)
	for i := len(all) - 1; i >= 0; i-- {
		v := all[i]
		if v.Observed < detail || !important(v) || pinned[v.ID] != 0 {
			continue
		}
		n := int64(len(encoded(v)) + 1)
		if reserve+n <= h.budget/4 {
			pinned[v.ID] = n
			reserve += n
		}
	}

	var keep []row
	var used int64
	seen := map[string]bool{}
	for i := len(all) - 1; i >= 0; i-- {
		v := all[i]
		if seen[v.ID] {
			continue
		}
		seen[v.ID] = true
		if v.Observed < summaryCut {
			continue
		}
		d := v.Observed[:10]
		a := sums[d]
		if a == nil {
			a = &agg{counts: map[string]int{}}
			sums[d] = a
		}
		if v.Kind == "summary" {
			a.ingest(v)
			if v.Data["healthDroppedThrough"] != nil {
				if cut, _ := v.Data["healthDroppedThrough"].(string); cut > a.healthThrough {
					a.healthThrough = cut
				}
			}
			var counts map[string]int
			_ = json.Unmarshal(encoded(v.Data["counts"]), &counts)
			for k, n := range counts {
				a.counts[k] += n
				a.count += n
			}
			if s, _ := v.Data["detailDroppedThrough"].(string); s > a.through {
				a.through = s
			}
			continue
		}
		n := int64(len(encoded(v)) + 1)
		if saved := pinned[v.ID]; saved > 0 {
			reserve -= saved
		}
		if v.Observed >= detail && used+n <= h.budget*3/4-reserve {
			keep = append(keep, v)
			used += n
			continue
		}
		a.ingest(v)
		if v.Kind == "health" && v.At > a.healthThrough {
			a.healthThrough = v.At
		}
		a.counts[v.Kind]++
		a.count++
		if v.Observed > a.through {
			a.through = v.Observed
		}
	}
	for d, a := range sums {
		if a.count == 0 {
			continue
		}
		data := Data{"counts": a.counts, "detailDroppedThrough": a.through}
		put(data, "healthDroppedThrough", a.healthThrough)
		a.finish(data)
		v := h.event("summary", d+"T00:00:00.000000000Z", a.through, "", data)
		keep = append(keep, v)
	}
	sort.SliceStable(keep, func(i, j int) bool { return keep[i].Observed < keep[j].Observed })
	var data bytes.Buffer
	for _, v := range keep {
		data.Write(encoded(v))
		data.WriteByte('\n')
	}
	for int64(data.Len()) > h.budget && len(keep) > 0 {
		data.Next(len(encoded(keep[0])) + 1)
		keep = keep[1:]
	}
	if e := replace(h.path, data.Bytes()); e != nil {
		return e
	}
	h.rows = keep
	h.size = int64(data.Len())
	h.day = ts[:10]
	h.index()
	return nil
}
func (h *history) state(out *[]row, kind, key, ts string, d Data) {
	if p, ok := h.last["k:"+digest(key)]; ok && bytes.Equal(encoded(p.Data), encoded(redact(d, h.secrets))) {
		return
	}
	*out = append(*out, h.event(kind, ts, ts, key, d))
}
func (h *history) setStream(out *[]row, name, state, reason, ts string) {
	d := Data{"stream": name, "state": state}
	if reason != "" {
		d["reason"] = reason
	}
	key := "coverage:" + name
	prev, exists := h.last["k:"+digest(key)]
	previous, _ := time.Parse(time.RFC3339Nano, prev.Observed)
	current, _ := time.Parse(time.RFC3339Nano, ts)
	if !exists || current.Sub(previous) >= 5*time.Minute {
		*out = append(*out, h.event("coverage", ts, ts, key, d))
	} else {
		h.state(out, "coverage", key, ts, d)
	}
	h.streams[name] = stream{state, ts, reason}
}

type eventHeap []Event

func (h eventHeap) Len() int           { return len(h) }
func (h eventHeap) Less(i, j int) bool { return older(h[i], h[j]) }
func (h eventHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *eventHeap) Push(v any)        { *h = append(*h, v.(Event)) }
func (h *eventHeap) Pop() any          { xs := *h; v := xs[len(xs)-1]; *h = xs[:len(xs)-1]; return v }
func older(a, b Event) bool {
	return a.Observed < b.Observed || (a.Observed == b.Observed && a.ID < b.ID)
}
func (h *history) page(from, to, kind, cursor string, limit int, filters map[string]string) (Data, error) {
	var boundary Event
	if cursor != "" {
		parts := strings.Split(cursor, "~")
		if len(parts) != 2 {
			return nil, errors.New("invalid cursor")
		}
		boundary = Event{Observed: parts[0], ID: parts[1]}
	}
	h.Lock()
	list := make(eventHeap, 0, limit+1)
	for _, v := range h.ids {
		if (cursor != "" && !older(v.Event, boundary)) || (from != "" && v.Observed < from) || (to != "" && v.Observed > to) || (kind != "" && v.Kind != kind) {
			continue
		}
		match := true
		for k, val := range filters {
			if val == "" {
				continue
			}
			if k == "source" {
				match = v.Source == val
			} else {
				match = v.Data[k] == val
			}
			if !match {
				break
			}
		}
		if match {
			if len(list) < limit+1 {
				heap.Push(&list, v.Event)
			} else if older(list[0], v.Event) {
				list[0] = v.Event
				heap.Fix(&list, 0)
			}
		}
	}
	st := map[string]stream{}
	for k, v := range h.streams {
		st[k] = v
	}
	coverage := Data{"lastPollAt": h.pollAt, "streams": st, "detailDroppedThrough": h.oldestDropped, "storageError": h.storageError, "connectionsSampled": st["connections"].State == "ok"}
	h.Unlock()
	sort.Slice(list, func(i, j int) bool { return older(list[j], list[i]) })
	next := ""
	if len(list) > limit {
		list = list[:limit]
		r := list[limit-1]
		next = r.Observed + "~" + r.ID
	}
	return Data{"version": 1, "events": []Event(list), "nextCursor": next, "coverage": coverage}, nil
}
