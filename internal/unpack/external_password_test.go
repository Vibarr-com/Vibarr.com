package unpack

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The stubs behave like the real tools on a locked archive: they fail without a password and
// take one either from the command line or, when asked to prompt, from standard input.
func TestExternalToolPasswordIsNotOnTheCommandLine(t *testing.T) {
	const secret = "example-archive-pass"
	cases := map[string]string{
		"unrar": `case " $* " in *" -p- "*) echo "Incorrect password for a.mkv"; exit 11 ;; esac
pw=
for a; do case "$a" in -p?*) pw=${a#-p} ;; -p) IFS= read -r pw ;; esac; done
[ "$pw" = "` + secret + `" ] || { echo "Incorrect password for a.mkv"; exit 11; }
for last; do :; done
echo video > "${last}movie.mkv"`,
		"7zz": `pw= asked=0 out=
for a; do case "$a" in -p*) asked=1; pw=${a#-p} ;; -o*) out=${a#-o} ;; esac; done
[ "$asked" = 1 ] || IFS= read -r pw
[ "$pw" = "` + secret + `" ] || { echo "ERROR: Data Error in encrypted file. Wrong password? : a.mkv"; exit 2; }
echo video > "$out/movie.mkv"`,
	}
	for tool, script := range cases {
		t.Run(tool, func(t *testing.T) {
			_, config, _ := isolateTools(t)
			log := filepath.Join(t.TempDir(), "args.log")
			stubTool(t, config, tool, `echo "CALL $*" >> "`+log+`"`+"\n"+script)
			_, err, dest := externalExtract(t, Options{Passwords: []string{"not-this-one", secret}})
			if err != nil {
				t.Fatalf("extract with the right password among the candidates: %v", err)
			}
			if got := tree(t, dest); len(got) != 1 || got[0] != "movie.mkv" {
				t.Fatalf("unexpected output: %v", got)
			}
			args, _ := os.ReadFile(log)
			if strings.Contains(string(args), secret) || strings.Contains(string(args), "not-this-one") {
				t.Fatalf("a password was passed on the command line, where other local users can read it:\n%s", args)
			}
		})
	}
}
