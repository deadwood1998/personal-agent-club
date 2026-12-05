package browser

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
)

const museSideID = "146dc3a5-0099-4c72-be90-8b1c033752db"

func TestMuseSite(t *testing.T) {
	ctx := context.Background()
	cred := EncodeCredential(Credential{MachineID: "mac-2", Backend: "ego"})
	d := siteDriver(t, map[string]any{
		"signedIn, title": map[string]any{"signedIn": true, "title": "Chat — Wren"},
		"threads.push": map[string]any{"threads": []map[string]any{
			{"id": museSideID, "title": "联系商家打电话", "when": "周日"},
			{"id": "664F4567-E43B-497D-A2D4-AA827E02A801", "title": "", "when": "11月8日"},
			{"id": "not-a-thread", "title": "bogus", "when": ""},
		}},
		"__museMessages(ARGS.limit)":     map[string]any{"messages": []map[string]any{{"id": "u1", "role": "user", "text": "ping"}, {"id": "assistant-msg-1", "role": "assistant", "text": "pong"}}},
		"const before = await __read();": map[string]any{"sent": true, "clicked": true, "id": "u2"},
	})
	a := New(SiteMuse, d)
	acct, err := a.Verify(ctx, cred)
	if err != nil || acct.ExternalAccountID != "muse:mac-2" || acct.Alias != "Wren" {
		t.Fatalf("Verify = %+v, err=%v", acct, err)
	}
	sessions, err := a.ListSessions(ctx, cred)
	if err != nil || len(sessions) != 3 {
		t.Fatalf("ListSessions = %+v, err=%v", sessions, err)
	}
	// The main chat keeps the identity it had before side chats were listed.
	// The main chat's row has no date: it must not be stamped with the time of the read, which ranked it on top at
	// every sync.
	if m := sessions[0]; m.ExternalID != "main" || m.Kind != protocol.KindMain || m.Ref["url"] != "https://muse.ai/" || !m.CanSend ||
		m.LastActivityMs != 0 || m.ActivityApprox {
		t.Fatalf("main session = %+v", m)
	}
	side := sessions[1]
	if side.ExternalID != museSideID || side.Title != "联系商家打电话" || side.Kind != protocol.KindSide || side.ParentExternalID != "main" ||
		side.Ref["url"] != "https://muse.ai/thread/"+museSideID || !side.CanSend || side.LastActivityMs <= 0 || !side.ActivityApprox {
		t.Fatalf("side session = %+v", side)
	}
	if s := sessions[2]; s.ExternalID != "664f4567-e43b-497d-a2d4-aa827e02a801" || s.Title != "未命名旁聊" {
		t.Fatalf("untitled side session = %+v", s)
	}
	if sc := d.gotReqs[1].Script; !strings.Contains(sc, "thread_id") || strings.Contains(sc, "page.click") {
		t.Fatal("the session list does not read thread ids from the rows without clicking them")
	}

	for _, s := range sessions[:2] {
		page, err := a.ListMessages(ctx, cred, s.SessionRef(), provider.ListOptions{})
		if err != nil || len(page.Messages) != 2 || page.Messages[0].Role != protocol.RoleUser || page.Messages[1].Role != protocol.RoleAssistant ||
			page.Messages[0].Position >= page.Messages[1].Position {
			t.Fatalf("ListMessages %s = %+v, err=%v", s.ExternalID, page, err)
		}
	}
	read := d.gotReqs[len(d.gotReqs)-1].Script
	if !strings.Contains(read, `await page.goto("https://muse.ai/thread/`+museSideID+`")`) || !strings.Contains(read, `"thread":"`+museSideID+`"`) ||
		!strings.Contains(read, `if (!__museOn(ARGS.thread)) return { error: "no thread" };`) {
		t.Fatal("a side chat is not read on its own thread")
	}

	res, err := a.Send(ctx, cred, side.SessionRef(), provider.Outgoing{Text: "hi"}, provider.SendContext{})
	if err != nil || res.Status != provider.Sent || res.ExternalID != "u2" {
		t.Fatalf("Send = %+v, err=%v", res, err)
	}
	send := d.gotReqs[len(d.gotReqs)-1].Script
	for _, want := range []string{
		`await page.goto("https://muse.ai/thread/` + museSideID + `")`,
		`if (!ready) return { error: "not ready", unsent: true };`,
		`await page.fill("loc=css:" + sel, "");`,
		`if ((await draft()) !== ARGS.text) {`,
		`const still = await __read();`,
	} {
		if !strings.Contains(send, want) {
			t.Fatalf("send script lacks %q", want)
		}
	}
	// Nothing is typed before the page shows the thread with its messages.
	if strings.Index(send, `if (!ready) return`) > strings.Index(send, `page.fill(`) {
		t.Fatal("the send types before the thread is ready")
	}
	for _, r := range d.gotReqs {
		if r.Slot != "pac-muse" {
			t.Fatalf("slot %q", r.Slot)
		}
	}

	// A session that is not Muse's is not found, and nothing runs for it.
	n := len(d.gotReqs)
	if _, err := a.ListMessages(ctx, cred, provider.SessionRef{ExternalID: "chan_1"}, provider.ListOptions{}); provider.CodeOf(err) != provider.CodeNotFound {
		t.Fatalf("ListMessages on a foreign session = %v, want NOT_FOUND", err)
	}
	if _, err := a.Send(ctx, cred, provider.SessionRef{ExternalID: "../x"}, provider.Outgoing{Text: "hi"}, provider.SendContext{}); provider.CodeOf(err) != provider.CodeNotFound {
		t.Fatalf("Send to a foreign session = %v, want NOT_FOUND", err)
	}
	if len(d.gotReqs) != n {
		t.Fatal("a foreign session reached the browser")
	}

	// Signed out (a landing page with positive signed-out markers): AUTH_FAILED. A send whose message never reads back: unconfirmed.
	out := siteDriver(t, map[string]any{
		"signedIn, title":                map[string]any{"signedIn": false, "signedOut": true, "title": "Muse — Your Personal AI Agent from Meta"},
		"threads.push":                   map[string]any{"error": "auth"},
		"const before = await __read();": map[string]any{"sent": false, "clicked": true},
	})
	if _, err := New(SiteMuse, out).Verify(ctx, cred); !isAuthFailed(err) {
		t.Fatalf("Verify signed out = %v, want AUTH_FAILED", err)
	}
	if _, err := New(SiteMuse, out).ListSessions(ctx, cred); !isAuthFailed(err) {
		t.Fatalf("ListSessions signed out = %v, want AUTH_FAILED", err)
	}
	res, err = New(SiteMuse, out).Send(ctx, cred, sessions[0].SessionRef(), provider.Outgoing{Text: "hi"}, provider.SendContext{})
	if err != nil || res.Status != provider.Unconfirmed {
		t.Fatalf("Send not read back = %+v, err=%v", res, err)
	}
	auth := siteDriver(t, map[string]any{"const before = await __read();": map[string]any{"error": "auth"}})
	if _, err := New(SiteMuse, auth).Send(ctx, cred, sessions[0].SessionRef(), provider.Outgoing{Text: "hi"}, provider.SendContext{}); !isAuthFailed(err) {
		t.Fatalf("Send signed out = %v, want AUTH_FAILED", err)
	}

	// Signed-in home page whose title is plain "Muse" (no "—") and whose sidebar has no thread rows: succeeds with main only.
	plainHome := siteDriver(t, map[string]any{
		"signedIn, title": map[string]any{"signedIn": true, "title": "Muse"},
		"threads.push":    map[string]any{"threads": []any{}},
	})
	plainAcct, err := New(SiteMuse, plainHome).Verify(ctx, cred)
	if err != nil || plainAcct.ExternalAccountID != "muse:mac-2" || plainAcct.Alias != "" {
		t.Fatalf("Verify plain Muse title = %+v, err=%v", plainAcct, err)
	}
	plainSessions, err := New(SiteMuse, plainHome).ListSessions(ctx, cred)
	if err != nil || len(plainSessions) != 1 || plainSessions[0].ExternalID != "main" {
		t.Fatalf("ListSessions with collapsed sidebar = %+v, err=%v", plainSessions, err)
	}

	// A side chat that is gone (Muse redirects it to the main chat): NOT_FOUND for a read, nothing sent for a send.
	gone := siteDriver(t, map[string]any{
		"__museMessages(ARGS.limit)":     map[string]any{"error": "no thread"},
		"const before = await __read();": map[string]any{"error": "no thread"},
	})
	if _, err := New(SiteMuse, gone).ListMessages(ctx, cred, side.SessionRef(), provider.ListOptions{}); provider.CodeOf(err) != provider.CodeNotFound {
		t.Fatalf("ListMessages on a gone thread = %v, want NOT_FOUND", err)
	}
	gone = siteDriver(t, map[string]any{"const before = await __read();": map[string]any{"error": "no thread", "unsent": true}})
	res, err = New(SiteMuse, gone).Send(ctx, cred, side.SessionRef(), provider.Outgoing{Text: "hi"}, provider.SendContext{})
	if provider.CodeOf(err) != provider.CodeNotFound || !provider.IsRefusal(err) || res.Status == provider.Sent {
		t.Fatalf("Send to a gone thread = %+v, err=%v, want a NOT_FOUND refusal", res, err)
	}
}

// A send stopped before the click sent nothing: it is refused (the core records it failed), never unconfirmed. One
// stopped after the click stays unconfirmed.
func TestMuseSendOutcomes(t *testing.T) {
	ctx := context.Background()
	cred := EncodeCredential(Credential{MachineID: "mac-2", Backend: "ego"})
	ref := provider.SessionRef{ExternalID: museSideID}
	for _, msg := range []string{"no composer", "not sent"} {
		d := siteDriver(t, map[string]any{"const before = await __read();": map[string]any{"error": msg, "unsent": true}})
		res, err := New(SiteMuse, d).Send(ctx, cred, ref, provider.Outgoing{Text: "hi"}, provider.SendContext{})
		if !provider.IsRefusal(err) || provider.CodeOf(err) != provider.CodeRequestFailed || res.Status == provider.Unconfirmed {
			t.Fatalf("Send %q = %+v, err=%v, want a REQUEST_FAILED refusal", msg, res, err)
		}
	}
	// A page not ready before the click sent nothing: retryable UPSTREAM_ERROR refusal (safe to resend, never AUTH_FAILED or unconfirmed).
	notReady := siteDriver(t, map[string]any{"const before = await __read();": map[string]any{"error": "not ready", "unsent": true}})
	res, err := New(SiteMuse, notReady).Send(ctx, cred, ref, provider.Outgoing{Text: "hi"}, provider.SendContext{})
	var pe *provider.Error
	if !provider.IsRefusal(err) || !errors.As(err, &pe) || pe.Code != provider.CodeUpstreamError || !pe.Retryable || res.Status == provider.Unconfirmed {
		t.Fatalf("Send \"not ready\" = %+v, err=%v, want a retryable UPSTREAM_ERROR refusal", res, err)
	}
	d := siteDriver(t, map[string]any{"const before = await __read();": map[string]any{"error": "not sent", "clicked": true}})
	res, err = New(SiteMuse, d).Send(ctx, cred, ref, provider.Outgoing{Text: "hi"}, provider.SendContext{})
	if err != nil || res.Status != provider.Unconfirmed {
		t.Fatalf("Send not sent after the click = %+v, err=%v, want unconfirmed", res, err)
	}
	send := d.gotReqs[0].Script
	// Every stop before the click is marked unsent; none after it is.
	click := strings.Index(send, `page.click("loc=css:"`)
	if click < 0 || strings.Count(send[:click], "unsent: true") != 5 || strings.Contains(send[click:], "unsent") {
		t.Fatal("the send script does not mark exactly its stops before the click as unsent")
	}
	// A read-back counts only rows after the last one shown before the click.
	if !strings.Contains(send, `msgs.slice(last + 1)`) || strings.Contains(send, `!seen.has(`) {
		t.Fatal("the send reads back a message the page showed before, or one drawn above it")
	}
}

// The row's thread id is read without leaving the row, and an id more than one row resolves to is nobody's.
func TestMuseThreadRows(t *testing.T) {
	for _, want := range []string{`if (sn && sn !== row && sn instanceof Element) break;`, `return n === 1;`} {
		if !strings.Contains(museThreadJS, want) {
			t.Fatalf("museThreadJS lacks %q", want)
		}
	}
	d := siteDriver(t, map[string]any{"threads.push": map[string]any{"threads": []any{}}})
	if _, err := New(SiteMuse, d).ListSessions(context.Background(), EncodeCredential(Credential{MachineID: "mac-2", Backend: "ego"})); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(d.gotReqs[0].Script, `count.get(t.id) !== 1`) {
		t.Fatal("the session list keeps a thread id that more than one row resolves to")
	}
}

func TestMuseActivityMs(t *testing.T) {
	loc := time.FixedZone("PST", -8*3600)
	now := time.Date(2026, 11, 26, 10, 30, 0, 0, loc) // a Thursday
	endOf := func(y int, m time.Month, d int) int64 { return time.Date(y, m, d, 23, 59, 59, 0, loc).UnixMilli() }
	for label, want := range map[string]int64{
		"5m":           now.Add(-5 * time.Minute).UnixMilli(),
		"2h":           now.Add(-2 * time.Hour).UnixMilli(),
		"3 小时前":        now.Add(-3 * time.Hour).UnixMilli(),
		"刚刚":           now.UnixMilli(),
		"今天":           now.UnixMilli(),
		"昨天":           endOf(2026, 11, 25),
		"3d":           endOf(2026, 11, 23),
		"周日":           endOf(2026, 11, 22),
		"周四":           endOf(2026, 11, 19),
		"Mon":          endOf(2026, 11, 23),
		"11月8日":        endOf(2026, 11, 8),
		"9月29日 10:45":  endOf(2026, 9, 29),
		"12月30日":       endOf(2025, 12, 30),
		"2025年9月29日":   endOf(2025, 9, 29),
		"2025/1/2":     endOf(2025, 1, 2),
		"Nov 8":        endOf(2026, 11, 8),
		"Dec 30, 2025": endOf(2025, 12, 30),
		"9:13":         time.Date(2026, 11, 26, 9, 13, 0, 0, loc).UnixMilli(),
		"23:00":        time.Date(2026, 11, 25, 23, 0, 0, 0, loc).UnixMilli(),
		"":             0,
		"2月30日":        0,
		"whenever":     0,
	} {
		if got := museActivityMs(label, now); got != want {
			t.Errorf("museActivityMs(%q) = %v, want %v", label, time.UnixMilli(got).In(loc), time.UnixMilli(want).In(loc))
		}
	}
}

// A side chat the panel gives no title is 未命名旁聊, never named after where it sits in the panel or after its id:
// when another chat is deleted, falls past the list's cap, gets a title or loses one, the rest keep theirs. A titled
// chat keeps the panel's title, and no title holds a fragment of an id.
func TestMuseUntitledSideChats(t *testing.T) {
	cred := EncodeCredential(Credential{MachineID: "mac-2", Backend: "ego"})
	ids := make([]string, museMaxThreads+1)
	for i := range ids {
		ids[i] = fmt.Sprintf("%08x-0000-4000-8000-%012x", 0xa0000000+i, i)
	}
	// list is the sessions for the panel's rows, the most recent first; titled says which ids have a title.
	list := func(rows []string, titled map[string]string) map[string]string {
		t.Helper()
		threads := []map[string]any{}
		for _, id := range rows {
			threads = append(threads, map[string]any{"id": id, "title": titled[id], "when": "周日"})
		}
		d := siteDriver(t, map[string]any{"threads.push": map[string]any{"threads": threads}})
		got, err := New(SiteMuse, d).ListSessions(context.Background(), cred)
		if err != nil {
			t.Fatal(err)
		}
		titles := map[string]string{}
		for _, s := range got[1:] {
			titles[s.ExternalID] = s.Title
			if _, ok := titled[s.ExternalID]; ok {
				continue
			}
			if s.Title != "未命名旁聊" {
				t.Errorf("%s titled %q", s.ExternalID, s.Title)
			}
		}
		for _, s := range got {
			for i := 0; i+4 <= len(s.ExternalID); i++ {
				if strings.Contains(s.Title, s.ExternalID[i:i+4]) {
					t.Errorf("%s titled %q, a fragment of its id", s.ExternalID, s.Title)
					break
				}
			}
		}
		return titles
	}
	// The panel lists museMaxThreads chats, one of them titled.
	before := list(ids[:museMaxThreads], map[string]string{ids[3]: "周末计划"})
	if len(before) != museMaxThreads || before[ids[3]] != "周末计划" {
		t.Fatalf("first list = %v", before)
	}
	keep := func(step string, after map[string]string, changed ...string) {
		t.Helper()
		for id, title := range after {
			if slices.Contains(changed, id) {
				continue
			}
			if was, ok := before[id]; ok && was != title {
				t.Errorf("%s: %s went from %q to %q", step, id, was, title)
			}
		}
	}
	// One deleted (gone from the panel).
	rows := slices.Delete(slices.Clone(ids[:museMaxThreads]), 5, 6)
	keep("delete", list(rows, map[string]string{ids[3]: "周末计划"}))
	// A new chat at the top pushes the oldest past the cap.
	rows = ids[len(ids)-1:]
	rows = append(rows, ids[:museMaxThreads-1]...)
	after := list(rows, map[string]string{ids[3]: "周末计划"})
	if _, ok := after[ids[museMaxThreads-1]]; ok {
		t.Fatal("the oldest chat is still listed past the cap")
	}
	keep("past the cap", after)
	// One untitled chat gets a title; the titled one loses its title.
	after = list(ids[:museMaxThreads], map[string]string{ids[7]: "新标题"})
	if after[ids[7]] != "新标题" || after[ids[3]] != "未命名旁聊" {
		t.Fatalf("titled/untitled = %q / %q", after[ids[7]], after[ids[3]])
	}
	keep("titled", after, ids[7], ids[3])
}

// Cloudflare's "Verify you are human" in front of muse.ai is "human check", a page with positive signed-out markers
// is "auth", a blank/loading/error page with neither is "not ready", and any signed-in Muse surface is "signed in".
func TestMusePageTellsHumanCheckApart(t *testing.T) {
	prelude := challengeJS + museAuthJS
	expr := `__museSignedIn() ? "signed in" : ` + museSignedOutJS
	for _, tc := range []struct {
		name string
		page map[string]any
		want string
	}{
		{"interstitial form", map[string]any{"url": "https://muse.ai/", "selectors": []string{"#challenge-form"}}, `"human check"`},
		{"interstitial stage", map[string]any{"url": "https://muse.ai/", "selectors": []string{"#challenge-stage"}}, `"human check"`},
		{"turnstile frame", map[string]any{"url": "https://muse.ai/thread/" + museSideID, "selectors": []string{`iframe[src*="challenges.cloudflare.com"]`}}, `"human check"`},
		{"signed-out auth pane", map[string]any{"url": "https://muse.ai/", "selectors": []string{`[data-testid="native-auth-access-pane"]`}}, `"auth"`},
		{"signed-out hatch.login trace policy", map[string]any{"url": "https://muse.ai/", "htmlAttrs": map[string]string{"data-hatch-initial-trace-policy": "hatch.login"}}, `"auth"`},
		{"signed-out landing full markers", map[string]any{
			"url":       "https://muse.ai/",
			"title":     "Muse — Your Personal AI Agent from Meta",
			"htmlAttrs": map[string]string{"data-hatch-initial-trace-policy": "hatch.login"},
			"selectors": []string{`[data-testid="native-auth-access-pane"]`, `script[src*="/cdn-cgi/challenge-platform/"]`},
		}, `"auth"`},
		{"signed-out login path", map[string]any{"url": "https://muse.ai/login"}, `"auth"`},
		{"signed-out signin path", map[string]any{"url": "https://muse.ai/signin"}, `"auth"`},
		{"signed-out auth path", map[string]any{"url": "https://muse.ai/auth/callback"}, `"auth"`},
		{"blank hydrating home page", map[string]any{"url": "https://muse.ai/"}, `"not ready"`},
		{"blank hydrating thread page", map[string]any{"url": "https://muse.ai/thread/" + museSideID}, `"not ready"`},
		{"temporary 5xx error page", map[string]any{"url": "https://muse.ai/", "title": "502 Bad Gateway", "text": "502 Bad Gateway"}, `"not ready"`},
		{"challenge script alone without auth markers", map[string]any{"url": "https://muse.ai/", "selectors": []string{`script[src*="/cdn-cgi/challenge-platform/"]`}}, `"not ready"`},
		{"text only without interstitial or auth markers", map[string]any{"url": "https://muse.ai/", "title": "Just a moment...", "text": "Verify you are human"}, `"not ready"`},
		{"signed in with chat log", map[string]any{"url": "https://muse.ai/", "title": "Muse", "selectors": []string{`[role="log"][data-hatch-chat-column]`}}, `"signed in"`},
		{"signed in with a frame", map[string]any{"url": "https://muse.ai/", "selectors": []string{`[role="log"][data-hatch-chat-column]`, `iframe[src*="challenges.cloudflare.com"]`}}, `"signed in"`},
		{"signed in with thread row only", map[string]any{"url": "https://muse.ai/", "selectors": []string{`[data-testid="hatch-thread-row"]`}}, `"signed in"`},
		{"signed in with Chinese composer only", map[string]any{"url": "https://muse.ai/", "selectors": []string{`textarea[aria-label="消息"]`}}, `"signed in"`},
		{"signed in with English composer only", map[string]any{"url": "https://muse.ai/", "selectors": []string{`textarea[aria-label="Message" i]`}}, `"signed in"`},
		{"signed in wins over stale auth markers", map[string]any{
			"url":       "https://muse.ai/",
			"htmlAttrs": map[string]string{"data-hatch-initial-trace-policy": "hatch.login"},
			"selectors": []string{`textarea[aria-label="Message" i]`, `[data-testid="native-auth-access-pane"]`},
		}, `"signed in"`},
	} {
		if got := runPageJS(t, prelude, tc.page, expr); got != tc.want {
			t.Errorf("%s: %s, want %s", tc.name, got, tc.want)
		}
	}
	// When a signed-in marker (composer/thread row) is present but the chat column is not yet mounted, __museError()
	// must report "not ready", never "auth" or "human check".
	if got := runPageJS(t, prelude, map[string]any{
		"url":       "https://muse.ai/",
		"selectors": []string{`textarea[aria-label="Message" i]`, `iframe[src*="challenges.cloudflare.com"]`},
	}, museSignedOutJS); got != `"not ready"` {
		t.Errorf("partial signed-in page error = %s, want \"not ready\"", got)
	}

	for _, name := range []string{"verify", "list", "messages", "send", "quota"} {
		d := siteDriver(t, map[string]any{
			"signedIn, title":                map[string]any{"signedIn": true},
			"threads.push":                   map[string]any{"threads": []any{}},
			"__museMessages(ARGS.limit), 4":  map[string]any{},
			"const before = await __read();": map[string]any{"error": "not ready", "unsent": true},
			"window.__pacOrigFetch":          map[string]any{"unavailable": true},
		})
		a := New(SiteMuse, d)
		cred := EncodeCredential(Credential{MachineID: "mac-2", Backend: "ego"})
		switch name {
		case "verify":
			_, _ = a.Verify(context.Background(), cred)
		case "list":
			_, _ = a.ListSessions(context.Background(), cred)
		case "messages":
			_, _ = a.ListMessages(context.Background(), cred, provider.SessionRef{ExternalID: "main"}, provider.ListOptions{})
		case "send":
			_, _ = a.Send(context.Background(), cred, provider.SessionRef{ExternalID: "main"}, provider.Outgoing{Text: "hi"}, provider.SendContext{})
		case "quota":
			_, _ = a.ReadQuota(context.Background(), cred)
		}
		sc := d.gotReqs[0].Script
		if !strings.Contains(sc, "const __challenged") || !strings.Contains(sc, "const __museSignedOut") {
			t.Errorf("the %s script lacks positive signed-out / human-check helpers", name)
		}
		if name != "verify" && !strings.Contains(sc, museSignedOutJS) {
			t.Errorf("the %s script does not use %s", name, museSignedOutJS)
		}
	}
	// readQuota stays on signed-in muse.ai pages but reloads when the tab is on /login, /signin, or /auth.
	qd := &scriptDriver{answer: func(string) (RunResult, error) { return RunResult{Output: `{"unavailable":true}`}, nil }}
	_, _ = New(SiteMuse, qd).ReadQuota(context.Background(), EncodeCredential(Credential{MachineID: "mac-2", Backend: "ego"}))
	if got := runTabScript(t, qd.scripts[0], "https://muse.ai/", "complete", nil).gotos(); len(got) != 0 {
		t.Errorf("readQuota on https://muse.ai/ reloaded: %v", got)
	}
	for _, u := range []string{"https://muse.ai/login", "https://muse.ai/signin", "https://muse.ai/auth"} {
		if got := runTabScript(t, qd.scripts[0], u, "complete", nil).gotos(); len(got) != 1 || got[0] != "https://muse.ai/" {
			t.Errorf("readQuota on %s gotos = %v, want [https://muse.ai/]", u, got)
		}
	}
}

// Muse's "human check" reaches the owner as HUMAN_CHECK_REQUIRED, positive signed-out as AUTH_FAILED, and a transient
// not-ready page as a retryable UPSTREAM_ERROR across verify, listSessions, listMessages and send (never AUTH_FAILED).
func TestMuseHumanCheckIsItsOwnCode(t *testing.T) {
	ctx := context.Background()
	cred := EncodeCredential(Credential{MachineID: "mac-2", Backend: "ego"})
	for _, tc := range []struct {
		msg       string
		code      string
		retryable bool
	}{
		{"human check", provider.CodeHumanCheck, false},
		{"auth", provider.CodeAuthFailed, false},
		{"not ready", provider.CodeUpstreamError, true},
	} {
		d := siteDriver(t, map[string]any{
			"signedIn, title":                map[string]any{"signedIn": false, "challenged": tc.msg == "human check", "signedOut": tc.msg == "auth"},
			"threads.push":                   map[string]any{"error": tc.msg},
			"__museMessages(ARGS.limit), 4":  map[string]any{"error": tc.msg},
			"const before = await __read();": map[string]any{"error": tc.msg, "unsent": true},
		})
		a := New(SiteMuse, d)
		check := func(op string, err error) {
			t.Helper()
			var pe *provider.Error
			if !errors.As(err, &pe) || pe.Code != tc.code || pe.Retryable != tc.retryable {
				t.Errorf("%s %q: %v, want code=%s retryable=%v", op, tc.msg, err, tc.code, tc.retryable)
			}
		}
		_, err := a.Verify(ctx, cred)
		check("verify", err)
		_, err = a.ListSessions(ctx, cred)
		check("list", err)
		_, err = a.ListMessages(ctx, cred, provider.SessionRef{ExternalID: museSideID}, provider.ListOptions{})
		check("messages", err)
		res, err := a.Send(ctx, cred, provider.SessionRef{ExternalID: museSideID}, provider.Outgoing{Text: "hi"}, provider.SendContext{})
		check("send", err)
		if !provider.IsRefusal(err) || res.Status != "" {
			t.Errorf("send %q: %+v, %v, want a %s refusal", tc.msg, res, err, tc.code)
		}
		qdrv := siteDriver(t, map[string]any{"window.__pacOrigFetch": map[string]any{"error": tc.msg}})
		if got, err := New(SiteMuse, qdrv).ReadQuota(ctx, cred); err != nil || len(got) != 0 {
			t.Errorf("readQuota %q: %+v, %v, want nil, nil", tc.msg, got, err)
		}
	}
}
