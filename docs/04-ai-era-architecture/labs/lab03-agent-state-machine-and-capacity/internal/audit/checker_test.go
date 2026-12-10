package audit

import "testing"

func TestUnit_ScanSourceCatchesAIGeneratedTraps(t *testing.T) {
	badCode := `package demo

import (
	"context"
	"net/http"
	"time"
)

type BadService struct {
	ctx context.Context
}

func (s *BadService) Run(urls []string, ch <-chan string) {
	for _, u := range urls {
		go func(target string) {
			_, _ = http.Get(target)
		}(u)
	}
	for {
		select {
		case <-ch:
		case <-time.After(time.Second):
			return
		}
	}
}

func Start() {
	_ = http.ListenAndServe(":8080", nil)
}
`
	findings, err := ScanSource("bad.go", badCode)
	if err != nil {
		t.Fatalf("ScanSource failed: %v", err)
	}

	gotRules := make(map[string]bool)
	for _, f := range findings {
		gotRules[f.RuleID] = true
	}

	wantRules := []string{
		"NO_CTX_IN_STRUCT",
		"NO_UNBOUNDED_GO_LOOP",
		"NO_BARE_HTTP_HELPER",
		"NO_TIME_AFTER_IN_LOOP",
		"NO_BARE_LISTEN_SERVE",
	}
	for _, r := range wantRules {
		if !gotRules[r] {
			t.Errorf("expected rule %s to trigger, findings=%+v", r, findings)
		}
	}
}

func TestUnit_ScanSourcePassesCleanSpecDrivenCode(t *testing.T) {
	cleanCode := `package demo

import (
	"context"
	"net/http"
	"time"
)

type CleanService struct {
	client *http.Client
}

func (s *CleanService) WaitOnce(ctx context.Context, ch <-chan string) error {
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ch:
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(time.Second)
		case <-timer.C:
			return nil
		}
	}
}

func NewServer(h http.Handler) *http.Server {
	return &http.Server{
		Addr:              ":8083",
		Handler:           h,
		ReadHeaderTimeout: 5 * time.Second,
	}
}
`
	findings, err := ScanSource("clean.go", cleanCode)
	if err != nil {
		t.Fatalf("ScanSource failed: %v", err)
	}
	if len(findings) != 0 {
		t.Fatalf("expected 0 findings for clean code, got %+v", findings)
	}
}
