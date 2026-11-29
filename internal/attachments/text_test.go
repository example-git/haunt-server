package attachments

import (
	"bytes"
	"testing"
)

func TestSupportedText(t *testing.T) {
	for _, nc := range []struct {
		name, contents string
		ok             bool
	}{
		{"sample.PY", "print('猫')\n", true}, {"notes.md", "# Header\r\n", true}, {"zip.txt", "PK\x03\x04", false}, {"app.txt", "MZ\x00", false}, {"bad.txt", "\xff", false}, {"empty.txt", "", false}, {"binary.exe", "some text", false}, {"files.zip", "a", false},
	} {
		data, err := readText(bytes.NewBufferString(nc.contents), int64(len(nc.contents)))
		if (IsTextFilename(nc.name) && err == nil) != nc.ok || nc.ok && string(data) != nc.contents {
			t.Fatal(nc.name, err)
		}
	}
}
