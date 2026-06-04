package idpsource

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"drifthound/internal/state"
)

// Config controls an InfraDots state source. Token and Organization are
// required; an empty Host defaults to app.infradots.com.
//
// When both Workspaces (exact names) and Prefixes are empty, every workspace
// in the org is included; otherwise the union of the two filters is selected.
type Config struct {
	Host         string
	Token        string
	Organization string

	Workspaces []string
	Prefixes   []string

	HTTPClient *http.Client

	Logf   func(format string, args ...any)
	Debugf func(format string, args ...any)
}

type Source struct {
	cfg    Config
	client *http.Client
}

func New(cfg Config) (*Source, error) {
	if cfg.Token == "" {
		return nil, fmt.Errorf("idp: token is required (--idp-token or IDP_TOKEN env)")
	}
	if cfg.Organization == "" {
		return nil, fmt.Errorf("idp: organization is required (--idp-org)")
	}
	if cfg.Host == "" {
		cfg.Host = "app.infradots.com"
	}
	client := cfg.HTTPClient
	if client == nil {
		client = http.DefaultClient
	}
	return &Source{cfg: cfg, client: client}, nil
}

func (s *Source) Discover(ctx context.Context) ([]state.Ref, error) {
	s.logf("idp: listing workspaces in %s", s.cfg.Organization)
	candidates, err := s.discoverCandidates(ctx)
	if err != nil {
		return nil, err
	}
	selected := selectWorkspaces(candidates, s.cfg.Workspaces, s.cfg.Prefixes)
	s.logf("idp: found %d workspace(s), %d selected after filters", len(candidates), len(selected))

	refs := make([]state.Ref, 0, len(selected))
	for i, w := range selected {
		w := w
		refs = append(refs, state.Ref{
			Name: fmt.Sprintf("idp:%s/%s", s.cfg.Organization, w.Name),
			Loader: &stateLoader{
				source:        s,
				workspaceID:   w.ID,
				workspaceName: w.Name,
				index:         i + 1,
				total:         len(selected),
			},
		})
	}
	return refs, nil
}

type workspace struct {
	ID   string
	Name string
}

// discoverCandidates returns the workspaces the API knows about, narrowed by
// the InfraDots ?name= filter when callers supplied prefixes / exact names.
// The org list endpoint's name filter is icontains, so the result is a
// superset that selectWorkspaces refines to strict matches.
func (s *Source) discoverCandidates(ctx context.Context) ([]workspace, error) {
	if len(s.cfg.Workspaces) == 0 && len(s.cfg.Prefixes) == 0 {
		return s.listWorkspaces(ctx, "")
	}
	seen := make(map[string]workspace)
	for _, term := range s.cfg.Prefixes {
		s.logf("idp: searching workspaces matching %q", term)
		page, err := s.listWorkspaces(ctx, term)
		if err != nil {
			return nil, err
		}
		for _, w := range page {
			seen[w.ID] = w
		}
	}
	for _, term := range s.cfg.Workspaces {
		s.logf("idp: searching workspaces matching %q", term)
		page, err := s.listWorkspaces(ctx, term)
		if err != nil {
			return nil, err
		}
		for _, w := range page {
			seen[w.ID] = w
		}
	}
	out := make([]workspace, 0, len(seen))
	for _, w := range seen {
		out = append(out, w)
	}
	return out, nil
}

func (s *Source) listWorkspaces(ctx context.Context, search string) ([]workspace, error) {
	u := fmt.Sprintf("https://%s/api/organizations/%s/workspaces/", s.cfg.Host, s.cfg.Organization)
	if search != "" {
		u += "?name=" + url.QueryEscape(search)
	}
	resp, status, err := s.doAuthed(ctx, http.MethodGet, u)
	if err != nil {
		return nil, err
	}
	if status >= 400 {
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		return nil, fmt.Errorf("idp: list workspaces HTTP %d: %s", status, strings.TrimSpace(string(body)))
	}
	defer func() { _ = resp.Body.Close() }()

	// The org list endpoint returns a flat array, not paginated. If pagination
	// is added later, switch this to a paginated decoder.
	var rows []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&rows); err != nil {
		return nil, fmt.Errorf("idp: decode workspaces: %w", err)
	}
	out := make([]workspace, 0, len(rows))
	for _, r := range rows {
		out = append(out, workspace{ID: r.ID, Name: r.Name})
	}
	return out, nil
}

// selectWorkspaces enforces strict prefix / exact-match correctness over what
// the InfraDots ?name= substring filter returns. Duplicates from overlapping
// filters are removed via the exact-set early-continue.
func selectWorkspaces(all []workspace, exact, prefixes []string) []workspace {
	if len(exact) == 0 && len(prefixes) == 0 {
		return all
	}
	exactSet := make(map[string]struct{}, len(exact))
	for _, e := range exact {
		exactSet[e] = struct{}{}
	}
	var out []workspace
	for _, w := range all {
		if _, ok := exactSet[w.Name]; ok {
			out = append(out, w)
			continue
		}
		for _, p := range prefixes {
			if strings.HasPrefix(w.Name, p) {
				out = append(out, w)
				break
			}
		}
	}
	return out
}

type stateLoader struct {
	source        *Source
	workspaceID   string
	workspaceName string
	index         int
	total         int
}

func (l *stateLoader) Load(ctx context.Context) (io.ReadCloser, error) {
	l.source.logf("idp: [%d/%d] loading %s", l.index, l.total, l.workspaceName)

	// Step 1: find the current state version's id.
	csvURL := fmt.Sprintf("https://%s/api/tfe/v2/workspaces/%s/current-state-version",
		l.source.cfg.Host, l.workspaceID)
	csvResp, csvStatus, err := l.source.doAuthed(ctx, http.MethodGet, csvURL)
	if err != nil {
		return nil, err
	}
	if csvStatus == http.StatusNotFound {
		_ = csvResp.Body.Close()
		l.source.logf("idp: skipping %s (no current state version)", l.workspaceName)
		return nil, fmt.Errorf("idp: %s has no current state version: %w", l.workspaceName, state.ErrSkip)
	}
	if csvStatus >= 400 {
		body, _ := io.ReadAll(csvResp.Body)
		_ = csvResp.Body.Close()
		return nil, fmt.Errorf("idp: current-state-version for %s HTTP %d: %s", l.workspaceName, csvStatus, strings.TrimSpace(string(body)))
	}

	var meta struct {
		ID string `json:"id"`
	}
	decodeErr := json.NewDecoder(csvResp.Body).Decode(&meta)
	_ = csvResp.Body.Close()
	if decodeErr != nil {
		return nil, fmt.Errorf("idp: decode current-state-version for %s: %w", l.workspaceName, decodeErr)
	}
	if meta.ID == "" {
		l.source.logf("idp: skipping %s (current-state-version returned empty id)", l.workspaceName)
		return nil, fmt.Errorf("idp: %s returned empty state-version id: %w", l.workspaceName, state.ErrSkip)
	}

	// Step 2: download the state blob.
	dlURL := fmt.Sprintf("https://%s/api/tfe/v2/state-versions/%s/download",
		l.source.cfg.Host, meta.ID)
	dlResp, dlStatus, err := l.source.doAuthed(ctx, http.MethodGet, dlURL)
	if err != nil {
		return nil, err
	}
	if dlStatus >= 400 {
		body, _ := io.ReadAll(dlResp.Body)
		_ = dlResp.Body.Close()
		return nil, fmt.Errorf("idp: download state for %s HTTP %d: %s", l.workspaceName, dlStatus, strings.TrimSpace(string(body)))
	}
	return dlResp.Body, nil
}

// doAuthed sends a bearer-authed request and returns the response plus its
// status code. Callers handle status-code branching; the only error path here
// is for network / construction failures.
func (s *Source) doAuthed(ctx context.Context, method, u string) (*http.Response, int, error) {
	s.debugf("idp: %s %s", method, u)
	req, err := http.NewRequestWithContext(ctx, method, u, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Authorization", "Bearer "+s.cfg.Token)
	req.Header.Set("Accept", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("idp: request %s: %w", u, err)
	}
	return resp, resp.StatusCode, nil
}

func (s *Source) logf(format string, args ...any) {
	if s.cfg.Logf != nil {
		s.cfg.Logf(format, args...)
	}
}

func (s *Source) debugf(format string, args ...any) {
	if s.cfg.Debugf != nil {
		s.cfg.Debugf(format, args...)
	}
}
