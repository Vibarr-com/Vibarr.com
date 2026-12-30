package logring

import (
	"strings"
	"testing"
)

func TestScrubStringMasksHomeFolderNames(t *testing.T) {
	cases := []string{
		"open /home/barehomeuser: permission denied",
		"config folder is /home/barehomeuser",
		`open C:\Users\barehomeuser\AppData\Local\app\staging: access denied`,
		`{"path":"D:\\Users\\barehomeuser\\Videos"}`,
		`folder C:\Users\barehomeuser`,
	}
	for _, in := range cases {
		out := ScrubString(in)
		if strings.Contains(out, "barehomeuser") {
			t.Errorf("ScrubString(%q) = %q, still names the account", in, out)
		}
		if again := ScrubString(out); again != out {
			t.Errorf("second pass changed %q to %q", out, again)
		}
	}
	if got := ScrubString("open /home/sam/media/film.mkv"); got != "open /home/[redacted]/media/film.mkv" {
		t.Errorf("folder below the home folder changed: %q", got)
	}
}

// Windows account folders often hold a full name.
func TestScrubStringMasksWindowsNamesWithSpaces(t *testing.T) {
	cases := map[string]string{
		`open C:\Users\Jane Doe\Vibarr\Film.mkv: Access is denied.`: `open C:\Users\[redacted]\Vibarr\Film.mkv: Access is denied.`,
		`{"path":"D:\\Users\\Jane Doe\\Videos"}`:                    `{"path":"D:\\Users\\[redacted]\\Videos"}`,
		`{"path":"D:\\Users\\Jane Doe"}`:                            `{"path":"D:\\Users\\[redacted]"}`,
		`C:\\\\Users\\\\Jane Doe\\\\x`:                              `C:\\\\Users\\\\[redacted]\\\\x`,
		`C:/users/Jane Doe/x`:                                       `C:/users/[redacted]/x`,
		`C:\Users\Pat O'Doe\x`:                                      `C:\Users\[redacted]\x`,
		`C:\Users\Doe, Jane\x`:                                      `C:\Users\[redacted]\x`,
		`stat C:\Users\Jane Doe: Access is denied.`:                 `stat C:\Users\[redacted]: Access is denied.`,
		`C:\Users\Jane Doe`:                                         `C:\Users\[redacted]`,
		`moved C:\Users\sam to D:\Media\Film.mkv`:                   `moved C:\Users\[redacted] to D:\Media\Film.mkv`,
	}
	for in, want := range cases {
		out := ScrubString(in)
		if out != want {
			t.Errorf("ScrubString(%q) = %q, want %q", in, out, want)
		}
		if again := ScrubString(out); again != out {
			t.Errorf("second pass changed %q to %q", out, again)
		}
	}
}
