package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const stateFixture = `{"version":4,"resources":[
 {"mode":"managed","type":"aws_s3_bucket","name":"b","provider":"provider[\"registry.terraform.io/hashicorp/aws\"]","instances":[{"attributes":{"arn":"arn:aws:s3:::ghosty","id":"ghosty"}}]}
]}`

func newTestServer(t *testing.T) (*Server, *httptest.Server) {
	t.Helper()
	s := New("sekrit")
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	return s, ts
}

func TestAuth(t *testing.T) {
	_, ts := newTestServer(t)
	for _, auth := range []string{"", "Bearer wrong"} {
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/scans", strings.NewReader("{}"))
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("auth %q: status %d, want 401", auth, resp.StatusCode)
		}
	}
	// healthz needs no auth (kube probes).
	resp, err := http.Get(ts.URL + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("healthz = %d", resp.StatusCode)
	}
}

func TestUnknownScan(t *testing.T) {
	_, ts := newTestServer(t)
	if status, _ := get(t, ts.URL+"/v1/scans/nope"); status != http.StatusNotFound {
		t.Errorf("unknown id = %d, want 404", status)
	}
}

func TestScanLifecycle(t *testing.T) {
	_, ts := newTestServer(t)
	path := filepath.Join(t.TempDir(), "a.tfstate")
	if err := os.WriteFile(path, []byte(stateFixture), 0o600); err != nil {
		t.Fatal(err)
	}

	id := post(t, ts.URL, `{"globs":[`+jsonStr(path)+`]}`)
	e := poll(t, ts.URL, id)
	if e.Status != StatusDone {
		t.Fatalf("status = %q error = %q", e.Status, e.Error)
	}
	if e.Report == nil || e.Report.Summary.Ghost != 1 {
		t.Errorf("report = %+v", e.Report)
	}
}

func TestCheckOnlySkipsStates(t *testing.T) {
	_, ts := newTestServer(t)
	path := filepath.Join(t.TempDir(), "a.tfstate")
	if err := os.WriteFile(path, []byte(stateFixture), 0o600); err != nil {
		t.Fatal(err)
	}

	// check_only must stop after the probes: the glob is never read.
	id := post(t, ts.URL, `{"check_only":true,"globs":[`+jsonStr(path)+`]}`)
	e := poll(t, ts.URL, id)
	if e.Status != StatusDone {
		t.Fatalf("status = %q error = %q", e.Status, e.Error)
	}
	if len(e.Report.States) != 0 || e.Report.Summary.Ghost != 0 {
		t.Errorf("check_only loaded states: %+v", e.Report)
	}
}

func TestSweep(t *testing.T) {
	s, ts := newTestServer(t)
	s.mu.Lock()
	s.scans["old"] = &entry{Status: StatusDone, created: time.Now().Add(-2 * time.Hour)}
	s.scans["live"] = &entry{Status: StatusRunning, created: time.Now().Add(-2 * time.Hour)}
	s.mu.Unlock()

	if status, _ := get(t, ts.URL+"/v1/scans/old"); status != http.StatusNotFound {
		t.Errorf("expired scan = %d, want 404", status)
	}
	if status, _ := get(t, ts.URL+"/v1/scans/live"); status != http.StatusOK {
		t.Errorf("running scan swept: %d", status)
	}
}

func post(t *testing.T, base, body string) string {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, base+"/v1/scans", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer sekrit")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("POST = %d", resp.StatusCode)
	}
	var out struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || out.ID == "" {
		t.Fatalf("decode id: %v %q", err, out.ID)
	}
	return out.ID
}

func get(t *testing.T, url string) (int, *entry) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	req.Header.Set("Authorization", "Bearer sekrit")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var e entry
	_ = json.NewDecoder(resp.Body).Decode(&e)
	return resp.StatusCode, &e
}

func poll(t *testing.T, base, id string) *entry {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		status, e := get(t, base+"/v1/scans/"+id)
		if status != http.StatusOK {
			t.Fatalf("GET scan = %d", status)
		}
		if e.Status != StatusRunning {
			return e
		}
		if time.Now().After(deadline) {
			t.Fatal("scan never finished")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func jsonStr(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
