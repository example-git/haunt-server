package attachments

import (
	"io"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const TextMaxBytes = 1 << 20
const TextContentType = "text/plain"

// Also exported in the client contract for the file picker and encrypted DMs.
var TextExtensions = strings.Fields(".txt .md .markdown .log .csv .json .yaml .yml .toml .py .js .jsx .mjs .cjs .ts .tsx .sh .bash .zsh .fish .ps1 .bat .cmd .rb .pl .lua .php")

func IsTextFilename(name string) bool {
	return slices.Contains(TextExtensions, strings.ToLower(filepath.Ext(name)))
}

func readText(r io.Reader, size int64) ([]byte, error) {
	if size < 1 || size > TextMaxBytes {
		return nil, ErrMedia
	}
	data, err := io.ReadAll(io.LimitReader(r, size+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) != size || !utf8.Valid(data) {
		return nil, ErrMedia
	}
	for _, char := range string(data) {
		if unicode.IsControl(char) && char != '\t' && char != '\n' && char != '\r' {
			return nil, ErrMedia
		}
	}
	return data, nil
}
