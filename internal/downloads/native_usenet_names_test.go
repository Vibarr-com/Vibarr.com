package downloads

import (
	"testing"

	"github.com/vibarr/vibarr/internal/nntp"
)

func namingJob(listed ...string) *nativeUsenetJob {
	job := &nativeUsenetJob{
		NZB:        &nntp.NZB{},
		FileNames:  map[string]string{},
		FinalNames: map[string]string{},
	}
	for _, name := range listed {
		job.NZB.Files = append(job.NZB.Files, nntp.NZBFile{Filename: name})
	}
	return job
}

func TestFinalNameFollowsTheArticlesWhenTheNZBListsShiftedNames(t *testing.T) {
	// The NZB lists three files one name too low; the articles carry the real names.
	job := namingJob("set.part2.rar", "set.part3.rar", "set.part4.rar", "set.sfv")
	job.FileNames["set.part2.rar"] = "set.part3.rar"
	job.FileNames["set.part3.rar"] = "set.part4.rar"
	job.FileNames["set.part4.rar"] = "set.part5.rar"
	job.FileNames["set.sfv"] = "set.sfv"

	seen := map[string]string{}
	for i := range job.NZB.Files {
		nf := &job.NZB.Files[i]
		name := chooseFinalName(job, nf)
		if prev, dup := seen[name]; dup {
			t.Fatalf("%s and %s would both be written as %s", prev, nf.Filename, name)
		}
		seen[name] = nf.Filename
		job.FinalNames[nf.Filename] = name
	}
	for listed, want := range map[string]string{
		"set.part2.rar": "set.part3.rar", "set.part3.rar": "set.part4.rar", "set.part4.rar": "set.part5.rar", "set.sfv": "set.sfv",
	} {
		if got := job.FinalNames[listed]; got != want {
			t.Errorf("file listed as %s: got %s, want %s", listed, got, want)
		}
	}
}

func TestFinalNameNeverTakesANameAnotherFileHolds(t *testing.T) {
	job := namingJob("a.rar", "b.rar", "c.rar")
	// b's articles claim a's name while a rightly keeps it; c's name is not known yet.
	job.FileNames["a.rar"] = "a.rar"
	job.FileNames["b.rar"] = "a.rar"
	job.FinalNames["a.rar"] = chooseFinalName(job, &job.NZB.Files[0])
	if got := chooseFinalName(job, &job.NZB.Files[1]); got != "b.rar" {
		t.Fatalf("b must keep its listed name when its articles claim a name in use, got %s", got)
	}

	// A file that already took b's listed name must not be overwritten when b falls back to it.
	job = namingJob("a.rar", "b.rar")
	job.FileNames["a.rar"] = "b.rar"
	job.FileNames["b.rar"] = "c.rar"
	job.FinalNames["a.rar"] = chooseFinalName(job, &job.NZB.Files[0])
	if job.FinalNames["a.rar"] != "b.rar" {
		t.Fatalf("a should follow its articles, got %s", job.FinalNames["a.rar"])
	}
	job.FileNames["b.rar"] = ""
	if got := chooseFinalName(job, &job.NZB.Files[1]); got == "b.rar" {
		t.Fatalf("b would overwrite the file that holds its listed name")
	}
}
