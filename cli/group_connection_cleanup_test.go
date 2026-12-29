package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"sync"
	"testing"
)

func groupCleanupReceipt(t *testing.T, r result) (map[string]any, groupConnectionCleanup) {
	t.Helper()
	d, ok := r.Data.(map[string]any)
	if !ok {
		t.Fatal("group result data missing")
	}
	c, ok := d["connectionCleanup"].(groupConnectionCleanup)
	if !ok {
		t.Fatal("group cleanup receipt missing")
	}
	return d, c
}

func TestGroupSelectCleanupClosesOnlyPreselectionIDs(t *testing.T) {
	for _, partial := range []bool{false, true} {
		t.Run(fmt.Sprintf("partial=%t", partial), func(t *testing.T) {
			var mu sync.Mutex
			current := "old"
			reads := 0
			var deletes []string
			a := proxyFixture(t, func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				switch r.Method + " " + r.URL.Path {
				case "GET /group/g":
					fixtureReply(w, map[string]any{"name": "g", "type": "Selector", "all": []string{"old", "new"}, "now": current})
				case "GET /connections":
					reads++
					if reads == 1 {
						if current != "old" {
							t.Error("snapshot taken after selection")
						}
						fmt.Fprint(w, `{"connections":[{"id":"old-a","chains":["old","g"]},{"id":"old-b","chains":["old","g"]},{"id":"other","chains":["outside","g2"]}]}`)
					} else {
						if partial {
							fmt.Fprint(w, `{"connections":[{"id":"old-b","chains":["old","g"]},{"id":"new-match","chains":["new","g"]},{"id":"other","chains":["outside","g2"]}]}`)
						} else {
							fmt.Fprint(w, `{"connections":[{"id":"new-match","chains":["new","g"]},{"id":"other","chains":["outside","g2"]}]}`)
						}
					}
				case "PUT /proxies/g":
					if reads != 1 {
						t.Error("mutation before old snapshot")
					}
					var body map[string]string
					if json.NewDecoder(r.Body).Decode(&body) != nil || body["name"] != "new" {
						t.Error("invalid requested selection")
					}
					current = "new"
					w.WriteHeader(204)
				case "DELETE /connections/old-a":
					if current != "new" {
						t.Error("old connection closed before selection")
					}
					deletes = append(deletes, "old-a")
					w.WriteHeader(204)
				case "DELETE /connections/old-b":
					if current != "new" {
						t.Error("old connection closed before selection")
					}
					deletes = append(deletes, "old-b")
					if partial {
						w.WriteHeader(503)
					} else {
						w.WriteHeader(404)
					}
				default:
					t.Errorf("unexpected operation %s %s", r.Method, r.URL.Path)
					w.WriteHeader(500)
				}
			})
			r := a.groupsCommand(context.Background(), []string{"select", "g", "new", "--close-old-connections"})
			d, c := groupCleanupReceipt(t, r)
			if d["selectionState"] != "verified" || d["memberChanged"] != true || d["trafficRouteVerified"] != false || c.Batch == nil {
				t.Fatalf("verified selection or cleanup evidence lost")
			}
			if c.Batch.ObservedTargets != 2 || c.Batch.RequestsSent != 2 || c.Batch.RemainingTargets == nil || len(c.Batch.Items) != 2 {
				t.Fatal("wrong snapshot receipt")
			}
			if c.Batch.Items[0].Request != "accepted" || c.Batch.Items[0].Effect != "absent" {
				t.Fatal("first close unconfirmed")
			}
			if partial {
				if r.State != "partial" || r.Error.exit != 4 || c.State != "unknown" || *c.Batch.RemainingTargets != 1 || c.Batch.Items[1].Effect != "active" || c.Batch.Items[1].Request != "unknown" {
					t.Fatal("partial cleanup hid failed old connection")
				}
			} else {
				if r.State != "verified" || c.State != "verified" || *c.Batch.RemainingTargets != 0 || c.Batch.Items[1].Request != "failed" || c.Batch.Items[1].Error.HTTPStatus != 404 || c.Batch.Items[1].Effect != "absent" {
					t.Fatal("already-gone 404 incorrectly claimed a successful close request")
				}
			}
			mu.Lock()
			defer mu.Unlock()
			slices.Sort(deletes)
			if reads != 2 || !reflect.DeepEqual(deletes, []string{"old-a", "old-b"}) {
				t.Fatalf("non-snapshot IDs or wrong read count")
			}
		})
	}
}

func TestGroupCleanupNoOpAndDefaultSelectionNeverClose(t *testing.T) {
	for _, tc := range []struct {
		name, typ, now, fixed, want string
		optIn                       bool
		put                         bool
		reason                      string
	}{
		{"selector same", "Selector", "old", "", "old", true, false, "selection_already_matches"},
		{"default different", "Selector", "old", "", "new", false, true, ""},
		{"pin already effective", "URLTest", "new", "", "new", true, true, "effective_member_unchanged"},
		{"pin unchanged fixed", "URLTest", "new", "new", "new", true, false, "selection_already_matches"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := []string{}
			now, fixed := tc.now, tc.fixed
			a := proxyFixture(t, func(w http.ResponseWriter, r *http.Request) {
				calls = append(calls, r.Method+" "+r.URL.Path)
				switch r.Method + " " + r.URL.Path {
				case "GET /group/g":
					fixtureReply(w, map[string]any{"name": "g", "type": tc.typ, "all": []string{"old", "new"}, "now": now, "fixed": fixed})
				case "PUT /proxies/g":
					if tc.typ == "Selector" {
						now = tc.want
					} else {
						fixed = tc.want
					}
					w.WriteHeader(204)
				default:
					t.Errorf("unexpected close or connection read %s %s", r.Method, r.URL.Path)
					w.WriteHeader(500)
				}
			})
			args := []string{"select", "g", tc.want}
			if tc.optIn {
				args = append(args, "--close-old-connections")
			}
			r := a.groupsCommand(context.Background(), args)
			if r.State != "verified" {
				t.Fatal("selection failed")
			}
			if tc.optIn {
				_, c := groupCleanupReceipt(t, r)
				if c.State != "skipped" || c.Reason != tc.reason || c.Batch != nil {
					t.Fatalf("wrong skip receipt: %+v", c)
				}
			} else if _, exists := r.Data.(map[string]any)["connectionCleanup"]; exists {
				t.Fatal("default behavior changed")
			}
			want := []string{"GET /group/g"}
			if tc.put {
				want = append(want, "PUT /proxies/g", "GET /group/g")
			}
			if !reflect.DeepEqual(calls, want) {
				t.Fatalf("unexpected calls %v", calls)
			}
		})
	}
}

func TestGroupCleanupRequiresTrustedPreAndPostMemberState(t *testing.T) {
	for _, tc := range []struct {
		name, typ, initialNow, afterNow string
		missingChain, readbackMismatch  bool
		state, reason                   string
		write                           bool
	}{
		{"pre-member unknown", "Selector", "", "", false, false, "unknown", "previous_member_unknown", false},
		{"unattributed connection", "Selector", "old", "", true, false, "unknown", "preselection_attribution_unavailable", false},
		{"selector rejected readback", "Selector", "old", "old", false, true, "unknown", "selection_not_verified", true},
		{"fixed verified but member missing", "URLTest", "old", "", false, false, "partial", "member_readback_unknown", true},
		{"fixed verified but different member", "URLTest", "old", "other", false, false, "partial", "member_readback_mismatch", true},
		{"fixed verified with unchanged effective member", "URLTest", "old", "old", false, false, "verified", "effective_member_unchanged", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			written := false
			a := proxyFixture(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET /group/g":
					now, fixed := tc.initialNow, ""
					if written {
						now = tc.afterNow
						fixed = "new"
					}
					fixtureReply(w, map[string]any{"name": "g", "type": tc.typ, "all": []string{"old", "new", "other"}, "now": now, "fixed": fixed})
				case "GET /connections":
					if tc.missingChain {
						fmt.Fprint(w, `{"connections":[{"id":"old-a"}]}`)
					} else {
						fmt.Fprint(w, `{"connections":[{"id":"old-a","chains":["g"]}]}`)
					}
				case "PUT /proxies/g":
					written = true
					w.WriteHeader(204)
				default:
					t.Errorf("unexpected cleanup on uncertain/unchanged selection %s %s", r.Method, r.URL.Path)
					w.WriteHeader(500)
				}
			})
			r := a.groupsCommand(context.Background(), []string{"select", "g", "new", "--close-old-connections"})
			data, c := groupCleanupReceipt(t, r)
			if !tc.write && data["selectionState"] != "not_sent" {
				t.Fatal("preflight failure reported selection as sent")
			}
			if tc.state == "partial" && data["selectionState"] != "verified" {
				t.Fatal("unconfirmed effective member erased verified policy selection")
			}
			if r.State != tc.state || c.Reason != tc.reason || c.Batch != nil || written != tc.write {
				t.Fatalf("unexpected state=%s reason=%s wrote=%t", r.State, c.Reason, written)
			}
		})
	}
}
