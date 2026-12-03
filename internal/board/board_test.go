package board

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zyaochen/jarvis/internal/schedule"
	"github.com/zyaochen/jarvis/internal/task"
)

func get(t *testing.T, h http.Handler, path, host string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Host = host
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestBoardShowsLedgerReadOnly(t *testing.T) {
	t.Setenv("JARVIS_HOME", t.TempDir())
	a, err := task.New(task.NewOpts{Title: "Ship <script>alert(1)</script>", Goal: "g", Accept: []string{"true"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := task.SetState(a.ID, task.AwaitingHuman, "director", "approve: jarvis approve --task x -- 'git push'"); err != nil {
		t.Fatal(err)
	}
	spec, _ := schedule.ParseSpec("0 9 * * 1", "")
	if _, err := schedule.Add(schedule.Schedule{Name: "weekly", Title: "Weekly report", Spec: spec, Prompt: "p", Accept: []string{"true"}}); err != nil {
		t.Fatal(err)
	}
	h := Handler()

	rec := get(t, h, "/", "127.0.0.1:7878")
	body := rec.Body.String()
	if rec.Code != 200 || !strings.Contains(body, a.ID) || !strings.Contains(body, "weekly") || !strings.Contains(body, "git push") {
		t.Fatalf("index: %d\n%s", rec.Code, body)
	}
	if strings.Contains(body, "<script>") || !strings.Contains(rec.Header().Get("Content-Security-Policy"), "default-src 'none'") {
		t.Fatal("titles must be escaped and scripts disallowed")
	}
	if rec := get(t, h, "/task/"+a.ID, "localhost:7878"); rec.Code != 200 || !strings.Contains(rec.Body.String(), "TASK.md") {
		t.Fatalf("task page: %d", rec.Code)
	}
	if rec := get(t, h, "/api/state", "127.0.0.1:7878"); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"Waiting"`) {
		t.Fatalf("api: %d", rec.Code)
	}
	for _, path := range []string{"/task/..", "/task/" + a.ID[:8], "/task/nope"} {
		// 404, or the mux's redirect to the cleaned path for "..".
		if rec := get(t, h, path, "127.0.0.1:7878"); rec.Code != 404 && rec.Code != 307 {
			t.Errorf("%s: want 404, got %d", path, rec.Code)
		}
	}
	if rec := get(t, h, "/", "evil.example:7878"); rec.Code != 403 {
		t.Fatalf("non-loopback Host must be refused (DNS rebinding): %d", rec.Code)
	}
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	req.Host = "127.0.0.1"
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("board is read-only: POST got %d", rec.Code)
	}
}
