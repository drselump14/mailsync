package daemon

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/drselump14/mailsync/internal/config"
	"github.com/drselump14/mailsync/internal/todoist"
)

func TestTodoistPass(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"id": r.URL.Path[len("/tasks/"):], "checked": r.URL.Path == "/tasks/done"})
	}))
	defer srv.Close()
	root := t.TempDir()
	cfg := &config.Config{Index: config.Index{Path: filepath.Join(root, "index.db")},
		Todoist: config.Todoist{Enabled: true, TokenCmd: "echo tok", API: srv.URL},
		Accounts: []config.Account{{Name: "w", Maildir: filepath.Join(root, "w"), OfflineimapAccount: "w", Sep: ".",
			ArchiveFolder: "Archive", PushDeletes: true, PushNew: true}}}
	for name, id := range map[string]string{"1,U=1:2,FS": "a@x", "2,U=2:2,FS": "b@x"} {
		p := filepath.Join(root, "w", "INBOX", "cur", name)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte("Message-ID: <"+id+">\nSubject: s\n\nx\n"), 0o644)
	}
	os.MkdirAll(filepath.Join(root, "w", "INBOX", "new"), 0o755)
	links := &todoist.Links{Path: todoist.LinksPath(cfg)}
	links.Put(todoist.Link{TaskID: "done", Account: "w", MessageID: "a@x"})
	links.Put(todoist.Link{TaskID: "open", Account: "w", MessageID: "b@x"})
	var syncs int
	d := &Daemon{log: slog.New(slog.DiscardHandler)}
	d.todoistPass(context.Background(), cfg, links, func(string, []string) error { syncs++; return nil })
	if _, ok := links.Get("w", "a@x"); ok {
		t.Fatal("the done task's link kept")
	}
	if _, ok := links.Get("w", "b@x"); !ok {
		t.Fatal("the open task's link dropped")
	}
	left, _ := filepath.Glob(filepath.Join(root, "w", "INBOX", "cur", "*"))
	if len(left) != 1 || filepath.Base(left[0]) != "2,U=2:2,FS" || syncs != 2 {
		t.Fatalf("inbox: %v, %d syncs", left, syncs)
	}
}
