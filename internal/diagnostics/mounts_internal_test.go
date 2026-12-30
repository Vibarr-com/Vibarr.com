package diagnostics

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const dockerMountInfo = `635 326 0:81 / / rw,relatime - overlay overlay rw,lowerdir=/a:/b,upperdir=/c,workdir=/d
637 635 0:173 / /proc rw,nosuid,nodev,noexec,relatime - proc proc rw
638 635 0:174 / /dev rw,nosuid - tmpfs tmpfs rw,size=65536k,mode=755
643 638 0:177 / /dev/shm rw,nosuid,nodev,noexec,relatime - tmpfs shm rw,size=65536k
640 635 0:176 / /sys ro,nosuid,nodev,noexec,relatime - sysfs sysfs ro
644 635 254:1 /docker/volumes/cfg/_data /config rw,relatime master:1 - ext4 /dev/vda1 rw,discard
645 635 0:50 /user/data /data rw,noatime - fuse.shfs shfs rw,user_id=0,group_id=0
646 635 254:1 /x/hostname /etc/hostname rw,relatime - ext4 /dev/vda1 rw,discard
647 635 254:1 /x/hosts /etc/hosts rw,relatime - ext4 /dev/vda1 rw,discard
650 635 0:51 /user/My\040Movies /mnt/My\040Movies rw - fuse.shfs shfs rw
651 635 0:52 / /tmp/transcode rw - ext4 /dev/sdb1 rw
`

func TestParseMountInfoReadsMountPointsAndTypes(t *testing.T) {
	got := parseMountInfo(strings.NewReader(dockerMountInfo))
	if len(got) != 11 {
		t.Fatalf("got %d entries, want 11: %+v", len(got), got)
	}
	if got[0].MountPoint != "/" || got[0].FSType != "overlay" {
		t.Fatalf("root entry = %+v", got[0])
	}
	if got[6].MountPoint != "/data" || got[6].FSType != "fuse.shfs" {
		t.Fatalf("data entry = %+v", got[6])
	}
	if got[9].MountPoint != "/mnt/My Movies" {
		t.Fatalf("escaped space not decoded: %q", got[9].MountPoint)
	}
}

func TestDataMountPointsKeepsOnlyUserFolders(t *testing.T) {
	old := fsDir
	fsDir = func(p string) bool { return !strings.HasPrefix(p, "/etc/") }
	t.Cleanup(func() { fsDir = old })

	got := dataMountPoints(parseMountInfo(strings.NewReader(dockerMountInfo)), "/config")
	want := []string{"/data", "/mnt/My Movies"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("dataMountPoints = %v, want %v", got, want)
	}
}

func TestSuggestFoldersFollowsTheMounts(t *testing.T) {
	old := fsDir
	fsDir = func(string) bool { return false }
	t.Cleanup(func() { fsDir = old })

	media, staging := suggestFolders([]string{"/data"})
	if !reflect.DeepEqual(media, []string{"/data/media"}) || !reflect.DeepEqual(staging, []string{"/data/staging"}) {
		t.Fatalf("single /data mount: media=%v staging=%v", media, staging)
	}
	media, staging = suggestFolders([]string{"/downloads", "/movies", "/tv"})
	if !reflect.DeepEqual(media, []string{"/movies", "/tv"}) || !reflect.DeepEqual(staging, []string{"/downloads"}) {
		t.Fatalf("split mounts: media=%v staging=%v", media, staging)
	}
	media, staging = suggestFolders(nil)
	if len(media) != 0 || len(staging) != 0 {
		t.Fatalf("no mounts must give no suggestions: media=%v staging=%v", media, staging)
	}
}

func TestSuggestFoldersPrefersExistingSubfolders(t *testing.T) {
	root := t.TempDir()
	for _, d := range []string{"media", "torrents"} {
		if err := os.Mkdir(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	media, staging := suggestFolders([]string{root})
	if !reflect.DeepEqual(media, []string{filepath.Join(root, "media")}) || !reflect.DeepEqual(staging, []string{filepath.Join(root, "torrents")}) {
		t.Fatalf("media=%v staging=%v", media, staging)
	}
}

// fakeContainer makes the package believe it runs in a container whose only mapped folder is mounted.
func fakeContainer(t *testing.T, mounted string) {
	t.Helper()
	marker := filepath.Join(t.TempDir(), ".dockerenv")
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	real, err := filepath.EvalSymlinks(mounted)
	if err != nil {
		t.Fatal(err)
	}
	oldMarkers, oldRead := containerMarkers, readMountTable
	containerMarkers = []string{marker}
	readMountTable = func() []MountEntry {
		return []MountEntry{{MountPoint: "/", FSType: "overlay"}, {MountPoint: real, FSType: "ext4"}}
	}
	t.Cleanup(func() { containerMarkers, readMountTable = oldMarkers, oldRead })
}

func TestValidatePathRejectsFolderInsideTheContainerLayer(t *testing.T) {
	mounted := t.TempDir()
	unmounted := t.TempDir()
	fakeContainer(t, mounted)

	target := filepath.Join(unmounted, "media")
	res := ValidatePath(target, "", true)
	if res.Status != "error" || !res.ContainerLayer {
		t.Fatalf("folder outside every mount: status=%q container_layer=%v message=%q", res.Status, res.ContainerLayer, res.Message)
	}
	if !strings.Contains(res.Message, "erased when the container is updated") {
		t.Fatalf("message does not explain the risk: %q", res.Message)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("the folder must not be created inside the container layer (stat err=%v)", err)
	}

	ok := ValidatePath(filepath.Join(mounted, "media"), "", true)
	if ok.Status != "ok" || ok.ContainerLayer {
		t.Fatalf("folder on the mapped drive: status=%q container_layer=%v message=%q", ok.Status, ok.ContainerLayer, ok.Message)
	}
}

func TestValidatePathOutsideContainerIgnoresMounts(t *testing.T) {
	oldMarkers := containerMarkers
	containerMarkers = []string{filepath.Join(t.TempDir(), "absent")}
	t.Cleanup(func() { containerMarkers = oldMarkers })

	res := ValidatePath(t.TempDir(), "", false)
	if res.Status != "ok" || res.ContainerLayer {
		t.Fatalf("native install: status=%q container_layer=%v", res.Status, res.ContainerLayer)
	}
}

func TestSuggestFoldersInContainerWithoutMountsIsEmpty(t *testing.T) {
	fakeContainer(t, t.TempDir())
	readMountTable = func() []MountEntry { return []MountEntry{{MountPoint: "/", FSType: "overlay"}} }

	got := SuggestFolders("/config", "/data/media", "/data/staging")
	if !got.InContainer || len(got.Mounts) != 0 || len(got.Media) != 0 || len(got.Staging) != 0 {
		t.Fatalf("container without mapped folders must suggest nothing: %+v", got)
	}
}

func TestDoctorFlagsFoldersInsideTheContainerLayer(t *testing.T) {
	mounted := t.TempDir()
	unmounted := t.TempDir()
	fakeContainer(t, mounted)
	orig := networkFilesystemWarning
	networkFilesystemWarning = func(string) string { return "" }
	t.Cleanup(func() { networkFilesystemWarning = orig })

	if c := checkConfigFilesystem(unmounted); c.Status != "error" || !strings.Contains(c.Detail, "/config") {
		t.Fatalf("config folder inside the container must be an error that names /config: %+v", c)
	}
	if c := checkConfigFilesystem(mounted); c.Status != "ok" {
		t.Fatalf("config folder on a mapped volume: %+v", c)
	}
	if c := checkMountWritableSync("Media Library Mount", unmounted); c.Status != "error" || !strings.Contains(c.Detail, "inside the container") {
		t.Fatalf("media folder inside the container: %+v", c)
	}
	if c := checkMountWritableSync("Media Library Mount", mounted); c.Status != "ok" {
		t.Fatalf("media folder on a mapped volume: %+v", c)
	}
}

func TestValidatePathPermissionDeniedNamesTheUser(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write anywhere")
	}
	parent := t.TempDir()
	if err := os.Chmod(parent, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(parent, 0o755) })

	want := runAsLabel()
	created := ValidatePath(filepath.Join(parent, "media"), "", true)
	if created.Status != "error" || !strings.Contains(created.Message, "not allowed") || !strings.Contains(created.Message, want) {
		t.Fatalf("create in a read-only folder: %+v", created)
	}
	existing := ValidatePath(parent, "", false)
	if existing.Status != "error" || !strings.Contains(existing.Message, "not allowed") || !strings.Contains(existing.Message, want) {
		t.Fatalf("read-only folder: %+v", existing)
	}
}

func TestSuggestFoldersInContainerReportsTheUser(t *testing.T) {
	fakeContainer(t, t.TempDir())
	if got := SuggestFolders("/config", "/data/media", "/data/staging"); got.RunAs == "" {
		t.Fatalf("run_as missing: %+v", got)
	}
}

func TestSuggestFoldersSkipsMountsVibarrCannotWrite(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write anywhere")
	}
	// Create test mounts inside the working directory rather than /tmp (which systemMountPrefixes filters out on Linux).
	base, err := os.MkdirTemp(".", "mounts-test-*")
	if err != nil {
		t.Fatal(err)
	}
	baseAbs, err := filepath.Abs(base)
	if err != nil {
		t.Fatal(err)
	}
	rw := filepath.Join(baseAbs, "rw")
	ro := filepath.Join(baseAbs, "ro")
	if err := os.MkdirAll(rw, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(ro, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = os.Chmod(ro, 0o755)
		_ = os.RemoveAll(baseAbs)
	})
	if err := os.Chmod(ro, 0o555); err != nil {
		t.Fatal(err)
	}
	fakeContainer(t, rw)
	rwReal, _ := filepath.EvalSymlinks(rw)
	roReal, _ := filepath.EvalSymlinks(ro)
	readMountTable = func() []MountEntry {
		return []MountEntry{{MountPoint: "/", FSType: "overlay"}, {MountPoint: rwReal, FSType: "ext4"}, {MountPoint: roReal, FSType: "ext4"}}
	}

	got := SuggestFolders("/config", "", "")
	if len(got.Mounts) != 2 {
		t.Fatalf("both mounts are listed: %+v", got.Mounts)
	}
	for _, p := range append(append([]string{}, got.Media...), got.Staging...) {
		if strings.HasPrefix(p, roReal) {
			t.Fatalf("read-only mount suggested: %v", p)
		}
	}
	if len(got.Media) != 1 || len(got.Staging) != 1 {
		t.Fatalf("writable mount suggestions: media=%v staging=%v", got.Media, got.Staging)
	}
}
