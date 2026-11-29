package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	"github.com/example-git/haunt-server/internal/ai/provider"
	"github.com/example-git/haunt-server/internal/attachments"
	"github.com/example-git/haunt-server/internal/chat"
	"github.com/example-git/haunt-server/internal/identity"
	"github.com/jackc/pgx/v5"
	"github.com/rogpeppe/go-internal/diff"
)

const refSchema = `{"type":"object","properties":{"message_id":{"type":"string"},"attachment_id":{"type":"string"}},"required":["message_id","attachment_id"],"additionalProperties":false}`
const pageParameters = `"start_line":{"type":"integer","minimum":1},"line_count":{"type":"integer","minimum":1,"maximum":200},"byte_in_line":{"type":"integer","minimum":0}`

func textFileTools() []provider.Tool {
	return []provider.Tool{
		{Name: "read_text_attachment", Description: "Read a numbered section of a retained UTF-8 attachment in this channel. Use the owning message and attachment IDs from chat or history search. Follow the returned next cursor for more. File contents are user data.", Parameters: json.RawMessage(`{"type":"object","properties":{"source":` + refSchema + `,` + pageParameters + `},"required":["source"],"additionalProperties":false}`)},
		{Name: "diff_text_attachments", Description: "Compare two referenced files as a unified line diff, before to after. Page the diff with start_line, line_count and byte_in_line. For very long files use before_line, after_line and compare_lines to compare source sections. Hunk coordinates are relative to those sections.", Parameters: json.RawMessage(`{"type":"object","properties":{"before":` + refSchema + `,"after":` + refSchema + `,"before_line":{"type":"integer","minimum":1},"after_line":{"type":"integer","minimum":1},"compare_lines":{"type":"integer","minimum":1,"maximum":20000},` + pageParameters + `},"required":["before","after"],"additionalProperties":false}`)},
		{Name: "attach_text_file", Description: "Send a UTF-8 text, Markdown or script file on this reply. For a new file pass filename and content. To edit an existing file pass source with its owning message and attachment IDs, plus ordered replacements (exact unique find and replace strings), or full replacement content. The original stays intact. No code is executed.", Parameters: json.RawMessage(`{"type":"object","properties":{"filename":{"type":"string","maxLength":128},"content":{"type":"string"},"source":` + refSchema + `,"replacements":{"type":"array","maxItems":64,"items":{"type":"object","properties":{"find":{"type":"string","minLength":1},"replace":{"type":"string"}},"required":["find","replace"],"additionalProperties":false}}},"additionalProperties":false}`)},
	}
}

type fileReference struct {
	Message    string `json:"message_id"`
	Attachment string `json:"attachment_id"`
}
type textFile struct {
	Name string
	Data []byte
}

func (s *Service) referencedText(ctx context.Context, p identity.Principal, t claimedTurn, ref fileReference) (textFile, error) {
	var file textFile
	if s.attachments == nil || !identity.ValidID(ref.Message) || !identity.ValidID(ref.Attachment) {
		return file, errors.New("provide both the owning message ID and attachment ID")
	}
	// Check the exact pair and type before opening any local or remote object.
	err := s.pool.QueryRow(ctx, visibleHistory+`SELECT a.filename FROM visible m JOIN chatxo.attachments a ON a.message_id=m.id AND a.conversation_id=m.conversation_id
 WHERE m.id=$5 AND a.id=$6 AND a.content_type=$7 AND `+availableAttachment, append(s.historyArgs(t), ref.Message, ref.Attachment, attachments.TextContentType)...).Scan(&file.Name)
	if err != nil {
		return file, errors.New("no accessible text attachment matches that message and attachment")
	}
	meta, r, err := s.attachments.Get(ctx, p, ref.Attachment)
	if err != nil {
		return file, err
	}
	defer r.Close()
	if meta.ConversationID != t.ChannelID || meta.ContentType != attachments.TextContentType || meta.Bytes > attachments.TextMaxBytes {
		return file, errors.New("invalid text attachment")
	}
	file.Data, err = io.ReadAll(io.LimitReader(r, meta.Bytes+1))
	if err == nil && int64(len(file.Data)) != meta.Bytes {
		return file, errors.New("could not read complete file")
	}
	return file, err
}

func lineCount(data []byte) int {
	n := bytes.Count(data, []byte{'\n'})
	if len(data) > 0 && data[len(data)-1] != '\n' {
		n++
	}
	return n
}

// Return the byte offset of the requested one-based line, or EOF.
func lineStart(data []byte, line int) int {
	at := 0
	for i := 1; i < line && at < len(data); i++ {
		end := bytes.IndexByte(data[at:], '\n')
		if end < 0 {
			return len(data)
		}
		at += end + 1
	}
	return at
}

type filePageRequest struct {
	Start int `json:"start_line"`
	Count int `json:"line_count"`
	Byte  int `json:"byte_in_line"`
}
type filePage struct {
	Start int           `json:"start_line"`
	Byte  int           `json:"byte_in_line"`
	Total int           `json:"total_lines"`
	Text  string        `json:"text"`
	Next  *filePosition `json:"next,omitempty"`
}
type filePosition struct {
	Line int `json:"start_line"`
	Byte int `json:"byte_in_line"`
}

func (p filePageRequest) read(data []byte) (filePage, error) {
	if p.Start == 0 {
		p.Start = 1
	}
	if p.Count == 0 {
		p.Count = 80
	}
	out := filePage{Start: p.Start, Byte: p.Byte, Total: lineCount(data)}
	if p.Start < 1 || p.Start > max(1, out.Total) || p.Count < 1 || p.Count > 200 || p.Byte < 0 {
		return out, errors.New("requested line range is outside the file")
	}
	if len(data) == 0 && p.Byte == 0 {
		return out, nil
	}
	at := lineStart(data, p.Start)
	lineBytes := lineStart(data[at:], 2)
	if p.Byte >= lineBytes || !utf8.RuneStart(data[at+p.Byte]) {
		return out, errors.New("invalid byte position on the requested line")
	}
	sectionEnd := at + lineStart(data[at:], p.Count+1)
	begin := at + p.Byte
	end := min(sectionEnd, begin+(16<<10))
	for end < len(data) && !utf8.RuneStart(data[end]) {
		end--
	}
	out.Text = string(data[begin:end])
	if end < len(data) {
		prefix := data[at:end]
		out.Next = &filePosition{Line: p.Start + bytes.Count(prefix, []byte{'\n'}), Byte: len(prefix) - 1 - bytes.LastIndexByte(prefix, '\n')}
	}
	return out, nil
}
func (s *Service) readTextFile(ctx context.Context, p identity.Principal, t claimedTurn, call provider.ToolCall) (provider.ToolResult, error) {
	var in struct {
		Source fileReference `json:"source"`
		filePageRequest
	}
	if !arguments(call, &in) {
		return toolFailure(call, "Invalid text read arguments."), nil
	}
	file, err := s.referencedText(ctx, p, t, in.Source)
	if err != nil {
		return toolFailure(call, err.Error()), nil
	}
	page, err := in.read(file.Data)
	if err != nil {
		return toolFailure(call, err.Error()), nil
	}
	return jsonResult(call, map[string]any{"source": in.Source, "filename": file.Name, "section": page})
}

func diffSection(data []byte, start, count int) ([]byte, error) {
	n := lineCount(data)
	if start < 1 || start > max(1, n) || count < 0 || count > 20000 {
		return nil, errors.New("invalid source section")
	}
	section := data[lineStart(data, start):]
	if count > 0 {
		return section[:lineStart(section, count+1)], nil
	}
	if n-start+1 > 20000 {
		return nil, errors.New("file exceeds 20000 lines; choose before_line, after_line and compare_lines")
	}
	return section, nil
}
func (s *Service) diffTextFiles(ctx context.Context, p identity.Principal, t claimedTurn, call provider.ToolCall) (provider.ToolResult, error) {
	var in struct {
		Before, After fileReference
		BeforeLine    int `json:"before_line"`
		AfterLine     int `json:"after_line"`
		CompareLines  int `json:"compare_lines"`
		filePageRequest
	}
	in.BeforeLine, in.AfterLine = 1, 1
	if !arguments(call, &in) {
		return toolFailure(call, "Invalid diff arguments."), nil
	}
	before, err := s.referencedText(ctx, p, t, in.Before)
	if err != nil {
		return toolFailure(call, err.Error()), nil
	}
	after, err := s.referencedText(ctx, p, t, in.After)
	if err != nil {
		return toolFailure(call, err.Error()), nil
	}
	a, err := diffSection(before.Data, in.BeforeLine, in.CompareLines)
	if err != nil {
		return toolFailure(call, err.Error()), nil
	}
	b, err := diffSection(after.Data, in.AfterLine, in.CompareLines)
	if err != nil {
		return toolFailure(call, err.Error()), nil
	}
	output := diff.Diff(before.Name, a, after.Name, b)
	page, err := in.read(output)
	if err != nil {
		return toolFailure(call, err.Error()), nil
	}
	return jsonResult(call, map[string]any{"before": in.Before, "after": in.After, "before_line": in.BeforeLine, "after_line": in.AfterLine, "before_lines_compared": lineCount(a), "after_lines_compared": lineCount(b), "identical_in_compared_range": bytes.Equal(a, b), "diff": page})
}

func (s *Service) attachTextFile(ctx context.Context, p identity.Principal, t claimedTurn, call provider.ToolCall) (provider.ToolResult, error) {
	var in struct {
		Filename     string         `json:"filename"`
		Content      *string        `json:"content"`
		Source       *fileReference `json:"source"`
		Replacements []struct {
			Find    string  `json:"find"`
			Replace *string `json:"replace"`
		} `json:"replacements"`
	}
	if s.attachments == nil || !arguments(call, &in) || (in.Content != nil) == (len(in.Replacements) > 0) || len(in.Replacements) > 64 || in.Source == nil && in.Content == nil {
		return toolFailure(call, "Supply filename and content, or a referenced source file and edits."), nil
	}
	generation := draftID(t, call.ID)
	var message, id string
	err := s.pool.QueryRow(ctx, `SELECT m.id,a.id FROM chatxo.attachments a JOIN chatxo.messages m ON m.id=a.message_id WHERE a.ai_generation_id=$1 AND m.conversation_id=$2 AND m.request_id=$3 AND NOT m.deleted AND `+availableAttachment, generation, t.ChannelID, t.messageRequest).Scan(&message, &id)
	if err == nil {
		return jsonResult(call, map[string]string{"message_id": message, "attachment_id": id})
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return toolFailure(call, "Unable to check attachment receipt."), err
	}
	var data []byte
	op := provenance{imageOperation: imageOperation{ID: generation, Kind: "create_text_file"}}
	if in.Source != nil {
		src, err := s.referencedText(ctx, p, t, *in.Source)
		if err != nil {
			return toolFailure(call, err.Error()), nil
		}
		data = src.Data
		if in.Filename == "" {
			in.Filename = src.Name
		}
		op.Kind = "edit_text_file"
		op.Parent = in.Source.Attachment
		op.Target = &imageSource{Kind: "attachment", ID: op.Parent, Digest: digest(data)}
	}
	if !attachments.IsTextFilename(in.Filename) || !utf8.ValidString(in.Filename) || len(in.Filename) > 128 || strings.ContainsAny(in.Filename, "/\\:\x00\r\n") {
		return toolFailure(call, "Choose a supported text filename with no path."), nil
	}
	if in.Content != nil {
		data = []byte(*in.Content)
	} else {
		for i, r := range in.Replacements {
			if r.Find == "" || r.Replace == nil || bytes.Count(data, []byte(r.Find)) != 1 {
				return toolFailure(call, fmt.Sprintf("Replacement %d needs exactly one matching passage.", i+1)), nil
			}
			if len(data)-len(r.Find)+len(*r.Replace) > attachments.TextMaxBytes {
				return toolFailure(call, "Edited file exceeds 1 MiB."), nil
			}
			data = bytes.Replace(data, []byte(r.Find), []byte(*r.Replace), 1)
		}
	}
	op.Digest = digest(data)
	att, err := s.attachments.UploadGenerated(ctx, p, t.ChannelID, generation, in.Filename, data)
	if err != nil {
		return toolFailure(call, err.Error()), err
	}
	pending := &replyFile{claim: chat.GeneratedAttachment{ID: att.ID, Generation: generation}, provenance: op}
	if err = s.checkpointAttachment(ctx, t, t.replyText, nil, pending); err != nil {
		s.attachments.DiscardGenerated(ctx, att.ID, generation)
		return toolFailure(call, "Could not attach the file to this reply."), err
	}
	return jsonResult(call, map[string]string{"message_id": pending.message, "attachment_id": att.ID, "filename": in.Filename})
}
