package githubrunners

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strconv"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

type fixtureRunner struct {
	Name   string `yaml:"name"`
	Status string `yaml:"status"`
	Busy   bool   `yaml:"busy"`
}

type fixturePage struct {
	Status     int             `yaml:"status"`
	TotalCount int             `yaml:"totalCount"`
	Runners    []fixtureRunner `yaml:"runners"`
	RawBody    string          `yaml:"rawBody"`
}

type fixtureCase struct {
	Name        string          `yaml:"name"`
	Pages       []fixturePage   `yaml:"pages"`
	WantPages   int             `yaml:"wantPages"`
	WantRunners []fixtureRunner `yaml:"wantRunners"`
	WantErr     bool            `yaml:"wantErr"`
}

type manifest struct {
	RequiredNames []string `yaml:"requiredNames"`
}

type tokenStub struct {
	err error
}

func (t tokenStub) Token(context.Context) (string, error) {
	if t.err != nil {
		return "", t.err
	}
	return "test-token", nil
}

func loadFixture(t *testing.T) []fixtureCase {
	t.Helper()
	data, err := os.ReadFile("testdata/runners.yaml")
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	var cases []fixtureCase
	if err := yaml.Unmarshal(data, &cases); err != nil {
		t.Fatalf("parse fixture: %v", err)
	}
	mdata, err := os.ReadFile("testdata/runners_manifest.yaml")
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	var m manifest
	if err := yaml.Unmarshal(mdata, &m); err != nil {
		t.Fatalf("parse manifest: %v", err)
	}
	seen := make(map[string]bool, len(cases))
	for _, tc := range cases {
		seen[tc.Name] = true
	}
	for _, req := range m.RequiredNames {
		if !seen[req] {
			t.Fatalf("required fixture case %q missing from runners.yaml", req)
		}
	}
	return cases
}

func TestListRunners(t *testing.T) {
	for _, tc := range loadFixture(t) {
		t.Run(tc.Name, func(t *testing.T) {
			pagesRequested := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/orgs/peasant-labs/actions/runners" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				if got := r.Header.Get("Authorization"); got != "Bearer test-token" {
					t.Errorf("Authorization = %q, want Bearer test-token", got)
				}
				pageNum, err := strconv.Atoi(r.URL.Query().Get("page"))
				if err != nil || pageNum < 1 || pageNum > len(tc.Pages) {
					t.Errorf("unexpected page query %q", r.URL.Query().Get("page"))
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				pagesRequested++
				p := tc.Pages[pageNum-1]
				w.WriteHeader(p.Status)
				if p.RawBody != "" {
					_, _ = w.Write([]byte(p.RawBody))
					return
				}
				runners := make([]Runner, 0, len(p.Runners))
				for _, fr := range p.Runners {
					runners = append(runners, Runner{Name: fr.Name, Status: fr.Status, Busy: fr.Busy})
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"total_count": p.TotalCount,
					"runners":     runners,
				})
			}))
			defer server.Close()

			c, err := New(Config{
				Org:        "peasant-labs",
				Tokens:     tokenStub{},
				BaseURL:    server.URL,
				HTTPClient: server.Client(),
			})
			if err != nil {
				t.Fatalf("New: %v", err)
			}

			got, err := c.ListRunners(context.Background())
			if tc.WantErr {
				if err == nil {
					t.Fatalf("expected error, got %+v", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("ListRunners: %v", err)
			}
			if pagesRequested != tc.WantPages {
				t.Fatalf("pages requested = %d, want %d", pagesRequested, tc.WantPages)
			}
			want := make([]Runner, 0, len(tc.WantRunners))
			for _, fr := range tc.WantRunners {
				want = append(want, Runner{Name: fr.Name, Status: fr.Status, Busy: fr.Busy})
			}
			if len(got) == 0 && len(want) == 0 {
				return
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("runners = %+v, want %+v", got, want)
			}
		})
	}
}

func TestListRunnersTokenError(t *testing.T) {
	c, err := New(Config{
		Org:    "peasant-labs",
		Tokens: tokenStub{err: errors.New("token mint failed")},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := c.ListRunners(context.Background()); err == nil {
		t.Fatal("expected error when token source fails")
	}
}

func TestOrgFromURL(t *testing.T) {
	org, err := OrgFromURL("https://github.com/peasant-labs/")
	if err != nil || org != "peasant-labs" {
		t.Fatalf("OrgFromURL = (%q, %v), want (peasant-labs, nil)", org, err)
	}
	if _, err := OrgFromURL("https://github.com/peasant-labs/infra"); err == nil {
		t.Fatal("expected error for repo URL instead of org URL")
	}
}

func TestListRunnersTimeoutOnHungServer(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer server.Close()

	c, err := New(Config{
		Org:        "peasant-labs",
		Tokens:     tokenStub{},
		BaseURL:    server.URL,
		HTTPClient: server.Client(),
		Timeout:    50 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := c.ListRunners(context.Background()); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("ListRunners err = %v, want context.DeadlineExceeded", err)
	}
}

func TestListRunnersTransportError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	baseURL := server.URL
	client := server.Client()
	server.Close()

	c, err := New(Config{
		Org:        "peasant-labs",
		Tokens:     tokenStub{},
		BaseURL:    baseURL,
		HTTPClient: client,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := c.ListRunners(context.Background()); err == nil {
		t.Fatal("expected transport error against closed server")
	}
}

func TestNewValidation(t *testing.T) {
	if _, err := New(Config{Org: "", Tokens: tokenStub{}}); err == nil {
		t.Fatal("expected error for empty org")
	}
	if _, err := New(Config{Org: "peasant-labs", Tokens: nil}); err == nil {
		t.Fatal("expected error for nil tokens")
	}
	if _, err := New(Config{Org: "peasant-labs", Tokens: tokenStub{}, Timeout: -time.Second}); err == nil {
		t.Fatal("expected error for negative timeout")
	}
}
