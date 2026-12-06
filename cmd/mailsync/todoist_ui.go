package main

import (
	"context"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/drselump14/mailsync/internal/actlog"
	"github.com/drselump14/mailsync/internal/ctl"
	"github.com/drselump14/mailsync/internal/maildir"
	"github.com/drselump14/mailsync/internal/todoist"
)

type (
	mailTodoist struct { // a task was created (or not)
		subject string
		err     error
	}
	mailTodoDone struct { // a todo was completed
		subject string
		err     error
	}
)

func flagged(it *mailItem) bool {
	return strings.ContainsRune(maildir.FlagsOf(filepath.Base(it.Path)), 'F')
}

// toggleStar stars or unstars a mail and nothing else (F): no read
// change, no archive, no Todoist task; the flag is pushed to the server.
func (m *mailModel) toggleStar(it *mailItem) tea.Cmd {
	on := !flagged(it)
	ev := m.event(it, map[bool]string{true: actlog.Star, false: actlog.Unstar}[on])
	flags := maildir.FlagsOf(filepath.Base(it.Path))
	if on {
		flags += "F"
	} else {
		flags = strings.ReplaceAll(flags, "F", "")
	}
	np, err := maildir.RenameFlags(it.Path, maildir.NormFlags(flags))
	if err != nil {
		m.setFlash("star: "+err.Error(), true)
		return nil
	}
	m.movedPath(it, np)
	m.logAction(ev)
	m.sig = m.signature()
	if on {
		m.setFlash("starred: "+it.Subject, false)
	} else {
		m.setFlash("unstarred: "+it.Subject, false)
	}
	folder := "INBOX"
	if it.folder != "" { // a search result: its folder's account in full
		folder = ""
	}
	return m.push(map[string]bool{it.Account: true}, folder)
}

// todoistOn: tasks are made in Todoist (todoist.enabled).
func (m *mailModel) todoistOn() bool { return m.cfg.Todoist.Enabled }

func (m *mailModel) todoLinks() *todoist.Links {
	if m.tdLinks == nil {
		m.tdLinks = &todoist.Links{Path: todoist.LinksPath(m.cfg)}
	}
	return m.tdLinks
}

// todoToggle makes the mail a todo (starred, read; a Todoist task), or,
// already one, completes it (task closed, unstarred, archived).
func (m *mailModel) todoToggle(it *mailItem) tea.Cmd {
	if flagged(it) {
		return m.todoDone(it)
	}
	ev := m.event(it, actlog.Todo)
	line := ev.Summary
	if err := m.todo(it); err != nil {
		m.setFlash("todo: "+err.Error(), true)
		return nil
	}
	m.logAction(ev)
	m.setFlash("todo (starred): "+it.Subject, false)
	cmds := []tea.Cmd{m.push(map[string]bool{it.Account: true}, "INBOX")}
	if m.todoistOn() {
		m.setFlash("todo (starred), adding it to Todoist…", false)
		cmds = append(cmds, m.todoTask(*it, line))
	}
	return tea.Batch(cmds...)
}

// todoTask creates the Todoist task of a mail made a todo.
func (m *mailModel) todoTask(it mailItem, line string) tea.Cmd {
	cfg, links := m.cfg, m.todoLinks()
	return func() tea.Msg {
		c, err := todoist.New(cfg.Todoist)
		if err != nil {
			return mailTodoist{subject: it.Subject, err: err}
		}
		title := line
		if title == "" {
			title = it.Subject
		}
		desc := fmt.Sprintf("From: %s\nSubject: %s\nDate: %s\nAccount: %s\nMessage-ID: <%s>",
			it.From, it.Subject, it.Date.Format("2006-01-02 15:04"), it.Account, strings.Trim(it.ID, "<>"))
		if it.acct != nil && it.acct.Gmail() && it.ID != "" {
			desc += "\nGmail: https://mail.google.com/mail/#search/" + url.PathEscape("rfc822msgid:"+strings.Trim(it.ID, "<>"))
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		id, err := c.Create(ctx, todoist.Task{Content: title, Description: desc, DueString: todoist.DueFrom(line), DueLang: "en"})
		if err != nil {
			return mailTodoist{subject: it.Subject, err: err}
		}
		err = links.Put(todoist.Link{TaskID: id, Account: it.Account, MessageID: it.ID, Subject: it.Subject, At: time.Now()})
		return mailTodoist{subject: it.Subject, err: err}
	}
}

// todoDone completes a todo: its task closed, the mail unstarred (synced
// first, so the server drops the star) and archived.
func (m *mailModel) todoDone(it *mailItem) tea.Cmd {
	m.logAction(m.event(it, actlog.Done))
	m.setFlash("completing: "+it.Subject+"…", false)
	cfg, links, wait := m.cfg, m.todoLinks(), m.syncWaitFn
	acct, id, subject := it.Account, it.ID, it.Subject
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		if l, ok := links.Get(acct, id); ok {
			if c, err := todoist.New(cfg.Todoist); err == nil {
				if err := c.Close(ctx, l.TaskID); err != nil {
					return mailTodoDone{subject: subject, err: err}
				}
			}
			links.Delete(acct, id)
		}
		_, err := todoist.CompleteMail(ctx, cfg, acct, id, wait)
		return mailTodoDone{subject: subject, err: err}
	}
}

// syncWait asks the daemon to sync and waits for it.
func syncWait(socket string) todoist.SyncWait {
	return func(acct string, folders []string) error {
		targets := []string{acct}
		if folders != nil {
			targets = targets[:0]
			for _, f := range folders {
				targets = append(targets, acct+"/"+f)
			}
		}
		for _, t := range targets {
			resp, err := ctl.Call(socket, ctl.Request{Cmd: "sync", Target: t, Wait: true}, 3*time.Minute)
			if err != nil {
				return err
			}
			if resp.Error != "" {
				return fmt.Errorf("sync %s: %s", t, resp.Error)
			}
		}
		return nil
	}
}
