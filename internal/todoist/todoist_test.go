package todoist

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/drselump14/mailsync/internal/config"
)

func TestClient(t *testing.T) {
	var got []Task
	closed := map[string]bool{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(401)
			return
		}
		switch {
		case r.Method == "POST" && r.URL.Path == "/tasks":
			var tk Task
			json.NewDecoder(r.Body).Decode(&tk)
			if tk.DueString == "blursday" {
				w.WriteHeader(400)
				return
			}
			got = append(got, tk)
			json.NewEncoder(w).Encode(map[string]string{"id": "t1"})
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/close"):
			closed[strings.Split(r.URL.Path, "/")[2]] = true
			w.WriteHeader(204)
		case r.Method == "GET" && r.URL.Path == "/tasks/t1":
			json.NewEncoder(w).Encode(map[string]any{"id": "t1", "checked": closed["t1"]})
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	c, err := New(config.Todoist{TokenCmd: "echo tok", API: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	id, err := c.Create(ctx, Task{Content: "Review the plan", DueString: "blursday"})
	if err != nil || id != "t1" || len(got) != 1 || got[0].DueString != "" {
		t.Fatalf("create: %q %v %+v", id, err, got)
	}
	if d, err := c.Done(ctx, "t1"); err != nil || d {
		t.Fatal("open task done", err)
	}
	if err := c.Close(ctx, "t1"); err != nil {
		t.Fatal(err)
	}
	if d, _ := c.Done(ctx, "t1"); !d {
		t.Fatal("closed task not done")
	}
	if d, _ := c.Done(ctx, "gone"); !d {
		t.Fatal("deleted task (404) counts as done")
	}
	if err := c.Close(ctx, "gone"); err != nil {
		t.Fatal("closing a task already gone:", err)
	}
}

func TestDueFrom(t *testing.T) {
	for in, want := range map[string]string{
		"Asks you to review the plan by Friday.":         "friday",
		"Pay the invoice before Dec 10.":                 "dec 10",
		"Sign the lease by the end of the month, please": "end of the month",
		"Meeting on 2026-12-14 at the office.":           "2026-12-14",
		"A sale on shoes.":                               "",
		"Reply by tomorrow":                              "tomorrow",
	} {
		if got := DueFrom(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func TestLinks(t *testing.T) {
	l := &Links{Path: filepath.Join(t.TempDir(), "todoist.json")}
	l.Put(Link{TaskID: "1", Account: "w", MessageID: "<a@x>"})
	other := &Links{Path: l.Path} // the daemon, another process
	other.Put(Link{TaskID: "2", Account: "w", MessageID: "b@x"})
	if k, ok := l.Get("w", "a@x"); !ok || k.TaskID != "1" || len(l.All()) != 2 {
		t.Fatalf("%+v", l.All())
	}
	l.Delete("w", "<a@x>")
	if _, ok := other.Get("w", "a@x"); ok || len(other.All()) != 1 {
		t.Fatal("delete")
	}
}

func TestCompleteMail(t *testing.T) {
	root := t.TempDir()
	cfg := &config.Config{Index: config.Index{Path: filepath.Join(root, "index.db")},
		Accounts: []config.Account{{Name: "w", Maildir: filepath.Join(root, "w"), OfflineimapAccount: "w", Sep: ".",
			ArchiveFolder: "Archive", PushDeletes: true, PushNew: true}}}
	p := filepath.Join(root, "w", "INBOX", "cur", "1,U=1:2,FS")
	os.MkdirAll(filepath.Dir(p), 0o755)
	os.MkdirAll(filepath.Join(root, "w", "INBOX", "new"), 0o755)
	os.WriteFile(p, []byte("Message-ID: <a@x>\nFrom: A <a@x>\nSubject: Plan\n\nhi\n"), 0o644)
	var syncs []string
	var flagsAtFirstSync string
	sync := func(acct string, folders []string) error {
		if len(syncs) == 0 {
			m, _ := filepath.Glob(filepath.Join(root, "w", "INBOX", "cur", "*"))
			if len(m) == 1 {
				flagsAtFirstSync = filepath.Base(m[0])
			}
		}
		syncs = append(syncs, acct+":"+strings.Join(folders, ","))
		return nil
	}
	found, err := CompleteMail(context.Background(), cfg, "w", "<a@x>", sync)
	if err != nil || !found {
		t.Fatal(found, err)
	}
	if !strings.HasSuffix(flagsAtFirstSync, ":2,S") {
		t.Fatalf("the INBOX sync came before the star was dropped: %q", flagsAtFirstSync)
	}
	if m, _ := filepath.Glob(filepath.Join(root, "w", "INBOX", "*", "*")); len(m) != 0 {
		t.Fatalf("not archived: %v", m)
	}
	if len(syncs) != 2 || syncs[0] != "w:INBOX" {
		t.Fatalf("syncs: %v", syncs)
	}
}
