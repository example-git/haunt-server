package ai

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/example-git/haunt-server/internal/ai/provider"
	"github.com/example-git/haunt-server/internal/identity"
)

func TestTextAttachmentMessageScopeAndReply(t *testing.T) {
	f := fixture(t, 4<<20)
	ctx := context.Background()
	post := func(name, contents string, hidden bool) fileReference {
		t.Helper()
		a, err := f.s.attachments.Upload(ctx, f.p, f.channel.ID, name, int64(len(contents)), strings.NewReader(contents))
		if err != nil {
			t.Fatal(err)
		}
		m, err := f.ch.CreateWithVisibility(ctx, f.p, f.channel.ID, identity.NewID(), "document", "", []string{a.ID}, hidden)
		if err != nil {
			t.Fatal(err)
		}
		return fileReference{m.ID, a.ID}
	}
	private := post("private.txt", "private file contents", true)
	source := post("notes.md", "first\nprivate to tool\nlast\n", false)
	turn := f.claim(t)
	adapter, cred, err := f.s.credentials(ctx, turn.snapshot.AccountID)
	if err != nil {
		t.Fatal(err)
	}
	req, err := f.s.context(ctx, f.p, turn, adapter, cred)
	if err != nil {
		t.Fatal(err)
	}
	input, err := json.Marshal(req.Messages)
	if err != nil || !strings.Contains(string(input), source.Attachment) || strings.Contains(string(input), "private to tool") || strings.Contains(string(input), private.Attachment) {
		t.Fatal("unexpected implicit input", string(input), err)
	}
	for _, deny := range []fileReference{private, {source.Message, private.Attachment}, {private.Message, source.Attachment}, {"", source.Attachment}} {
		if _, err := f.s.referencedText(ctx, f.p, turn, deny); err == nil {
			t.Fatal("unauthorized pair", deny)
		}
	}
	call := func(name string, args any) provider.ToolCall {
		raw, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		return provider.ToolCall{ID: name, Name: name, Arguments: raw}
	}
	read, err := f.s.readTextFile(ctx, f.p, turn, call("read_text_attachment", map[string]any{"source": source, "start_line": 2, "line_count": 1}))
	if err != nil || read.IsError || !strings.Contains(read.Content, "private to tool") {
		t.Fatal(read, err)
	}
	edit := call("attach_text_file", map[string]any{"source": source, "replacements": []map[string]string{{"find": "private to tool", "replace": "updated"}}})
	turn.replyText = "Edited copy."
	result, err := f.s.attachTextFile(ctx, f.p, turn, edit)
	var out fileReference
	if err != nil || result.IsError || json.Unmarshal([]byte(result.Content), &out) != nil || out.Attachment == "" || out.Message == source.Message {
		t.Fatal(result, err)
	}
	retry, err := f.s.attachTextFile(ctx, f.p, turn, edit)
	if err != nil || retry.IsError || !strings.Contains(retry.Content, out.Attachment) {
		t.Fatal(retry, err)
	}
	diff, err := f.s.diffTextFiles(ctx, f.p, turn, call("diff_text_attachments", map[string]any{"before": source, "after": out}))
	if err != nil || diff.IsError || !strings.Contains(diff.Content, "-private to tool") || !strings.Contains(diff.Content, "+updated") {
		t.Fatal(diff, err)
	}
	var count int
	if err := f.s.pool.QueryRow(ctx, `SELECT count(*) FROM chatxo.messages WHERE id=$1 AND body=$2 AND attachment_ids=ARRAY[$3::uuid]`, out.Message, turn.replyText, out.Attachment).Scan(&count); err != nil || count != 1 {
		t.Fatal("edited file on wrong reply", count, err)
	}
}

func TestTextAttachmentPagesPreserveLongUTF8Lines(t *testing.T) {
	raw := []byte(strings.Repeat("界", 20000) + "\nlast\n")
	var text strings.Builder
	p := filePageRequest{Count: 1}
	for {
		page, err := p.read(raw)
		if err != nil {
			t.Fatal(err)
		}
		text.WriteString(page.Text)
		if page.Next == nil {
			break
		}
		p.Start, p.Byte = page.Next.Line, page.Next.Byte
	}
	if text.String() != string(raw) {
		t.Fatal("pagination lost bytes")
	}
}
