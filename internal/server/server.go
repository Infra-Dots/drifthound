// Package server is the HTTP control plane around scan: submit a scan with
// per-request credentials, poll its result. Request bodies carry cloud
// credentials and an idp token, so they are never logged.
package server

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"drifthound/internal/scan"
)

const (
	StatusRunning = "running"
	StatusDone    = "done"
	StatusError   = "error"
)

type Server struct {
	// Token is the shared bearer secret; requests without it are 401.
	Token string
	// MaxConcurrent bounds parallel scans; further scans queue.
	MaxConcurrent int
	// TTL is how long a finished scan stays pollable.
	TTL time.Duration
	// ScanTimeout cancels a scan that runs too long.
	ScanTimeout time.Duration
	Logf        func(format string, args ...any)

	sem   chan struct{}
	mu    sync.Mutex
	scans map[string]*entry
}

type entry struct {
	Status  string       `json:"status"`
	Report  *scan.Report `json:"report,omitempty"`
	Error   string       `json:"error,omitempty"`
	created time.Time
}

func New(token string) *Server {
	return &Server{
		Token:         token,
		MaxConcurrent: 2,
		TTL:           time.Hour,
		ScanTimeout:   30 * time.Minute,
		Logf:          func(string, ...any) {},
		scans:         map[string]*entry{},
	}
}

// Request is the POST /v1/scans body: scan options, per-request cloud
// credentials, and the idp state source (token minted per scan by idp).
type Request struct {
	CheckOnly       bool     `json:"check_only"`
	Providers       []string `json:"providers"`
	Accounts        []string `json:"accounts"`
	Regions         []string `json:"regions"`
	AWSRegion       string   `json:"aws_region"`
	ExcludeServices []string `json:"exclude_services"`

	// Globs are local tfstate paths — standalone/test use, not the cluster.
	Globs []string `json:"globs"`

	IDP struct {
		Org        string   `json:"org"`
		Host       string   `json:"host"`
		Token      string   `json:"token"`
		Workspaces []string `json:"workspaces"`
		Prefixes   []string `json:"prefixes"`
	} `json:"idp"`

	Credentials scan.Credentials `json:"credentials"`
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("POST /v1/scans", s.auth(s.create))
	mux.HandleFunc("GET /v1/scans/{id}", s.auth(s.get))
	return mux
}

func (s *Server) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		got := r.Header.Get("Authorization")
		want := "Bearer " + s.Token
		if s.Token == "" || subtle.ConstantTimeCompare([]byte(got), []byte(want)) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next(w, r)
	}
}

func (s *Server) create(w http.ResponseWriter, r *http.Request) {
	var req Request
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "bad request body", http.StatusBadRequest)
		return
	}
	id := newID()
	s.mu.Lock()
	s.sweep()
	s.scans[id] = &entry{Status: StatusRunning, created: time.Now()}
	s.mu.Unlock()

	go s.run(id, req)

	s.Logf("scan %s accepted (org=%q check_only=%v providers=%v)", id, req.IDP.Org, req.CheckOnly, req.Providers)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(map[string]string{"id": id})
}

func (s *Server) get(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.sweep()
	e, ok := s.scans[r.PathValue("id")]
	var snapshot entry
	if ok {
		snapshot = *e // copy under the lock; run() mutates the original
	}
	s.mu.Unlock()
	if !ok {
		http.Error(w, "unknown scan", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(snapshot)
}

func (s *Server) run(id string, req Request) {
	if s.sem == nil {
		s.mu.Lock()
		if s.sem == nil {
			s.sem = make(chan struct{}, s.MaxConcurrent)
		}
		s.mu.Unlock()
	}
	s.sem <- struct{}{}
	defer func() { <-s.sem }()

	ctx, cancel := context.WithTimeout(context.Background(), s.ScanTimeout)
	defer cancel()

	start := time.Now()
	rep, err := scan.Scan(ctx, scan.Options{
		CheckOnly:       req.CheckOnly,
		Providers:       req.Providers,
		Accounts:        req.Accounts,
		Regions:         req.Regions,
		AWSRegion:       req.AWSRegion,
		ExcludeServices: req.ExcludeServices,
		Globs:           req.Globs,
		IDPOrg:          req.IDP.Org,
		IDPHost:         req.IDP.Host,
		IDPToken:        req.IDP.Token,
		IDPWorkspaces:   req.IDP.Workspaces,
		IDPPrefixes:     req.IDP.Prefixes,
		Creds:           req.Credentials,
		Logf:            s.Logf,
	})

	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.scans[id]
	if e == nil { // swept while running: nothing to record
		return
	}
	if err != nil {
		e.Status = StatusError
		e.Error = err.Error()
		s.Logf("scan %s failed after %s: %v", id, time.Since(start).Round(time.Millisecond), err)
		return
	}
	e.Status = StatusDone
	e.Report = rep
	s.Logf("scan %s done in %s (drift=%d unscoped=%d ghost=%d errors=%d)",
		id, time.Since(start).Round(time.Millisecond),
		rep.Summary.Drift, rep.Summary.Unscoped, rep.Summary.Ghost, len(rep.Errors))
}

// sweep drops finished entries older than TTL. Callers hold s.mu.
func (s *Server) sweep() {
	cutoff := time.Now().Add(-s.TTL)
	for id, e := range s.scans {
		if e.Status != StatusRunning && e.created.Before(cutoff) {
			delete(s.scans, id)
		}
	}
}

func newID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
