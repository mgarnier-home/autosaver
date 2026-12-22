package restic

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// newTestRepo prépare un dépôt local ; le test est sauté si restic n'est pas installé (la CI l'installe).
func newTestRepo(t *testing.T) *Repo {
	t.Helper()
	if _, err := exec.LookPath("restic"); err != nil {
		t.Skip("restic absent du PATH")
	}
	dir := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", filepath.Join(dir, "cache"))
	return &Repo{Repository: filepath.Join(dir, "repo"), Password: "test", Host: "atlas"}
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o640); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// La restauration suit la commande que RESTORE.md donne pour un dossier de stops :
// snapshot:sous-dossier, --delete, et --exclude pour ce qui n'a pas été sauvegardé.
func TestBackupAndRestore(t *testing.T) {
	r := newTestRepo(t)
	src := t.TempDir()
	write(t, filepath.Join(src, "paperless/db/ibdata"), "base")
	write(t, filepath.Join(src, "paperless/export/old.zip"), "export")

	if err := r.Prepare(); err != nil {
		t.Fatalf("création du dépôt : %v", err)
	}
	// Un second Prepare ne doit pas recréer le dépôt.
	if err := r.Prepare(); err != nil {
		t.Fatalf("dépôt existant : %v", err)
	}

	sum, err := r.Backup([]string{filepath.Join(src, "paperless")}, []string{filepath.Join(src, "paperless/export")},
		[]string{"run-x", "stop"}, func(Status) {})
	if err != nil {
		t.Fatal(err)
	}
	if sum.SnapshotID == "" || sum.TotalFilesProcessed != 1 || sum.TotalBytesProcessed != 4 || sum.DataAddedPacked == 0 {
		t.Errorf("résumé : %+v", sum)
	}

	dest := t.TempDir()
	write(t, filepath.Join(dest, "export/keep.zip"), "gardé")
	write(t, filepath.Join(dest, "stale"), "à supprimer")
	restore := exec.Command("restic", "restore", sum.SnapshotID[:8]+":"+filepath.Join(src, "paperless"),
		"--target", dest, "--delete", "--exclude", "/export")
	restore.Env = append(os.Environ(), "RESTIC_REPOSITORY="+r.Repository, "RESTIC_PASSWORD="+r.Password)
	if out, err := restore.CombinedOutput(); err != nil {
		t.Fatalf("restauration : %v\n%s", err, out)
	}
	if got := read(t, filepath.Join(dest, "db/ibdata")); got != "base" {
		t.Errorf("contenu restauré : %q", got)
	}
	if _, err := os.Stat(filepath.Join(dest, "stale")); !os.IsNotExist(err) {
		t.Error("--delete aurait dû supprimer stale")
	}
	if read(t, filepath.Join(dest, "export/keep.zip")) != "gardé" {
		t.Error("le dossier exclu ne doit pas être touché par --delete")
	}
	if info, _ := os.Stat(filepath.Join(dest, "db/ibdata")); info.Mode().Perm() != 0o640 {
		t.Errorf("droits restaurés : %v", info.Mode().Perm())
	}

	doc, err := r.BackupFile("RESTORE.md", []byte("# doc"), []string{"restore-doc"})
	if err != nil || doc.SnapshotID == "" {
		t.Fatalf("RESTORE.md : %+v %v", doc, err)
	}
	dump := exec.Command("restic", "dump", "latest", "--tag", "restore-doc", "/RESTORE.md")
	dump.Env = restore.Env
	if out, err := dump.Output(); err != nil || string(out) != "# doc" {
		t.Errorf("restic dump : %q %v", out, err)
	}

	// Trois snapshots de paperless le même jour : restic garde le dernier du jour et le plus ancien
	// (rétention pas encore remplie), et retire celui du milieu.
	for range 2 {
		if _, err := r.Backup([]string{filepath.Join(src, "paperless")}, nil, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	if removed, err := r.Forget(7, 12); err != nil || removed != 1 {
		t.Errorf("forget : %d retirés, %v", removed, err)
	}
	if err := r.Prune(); err != nil {
		t.Error(err)
	}
	if err := r.Check("1/12"); err != nil {
		t.Error(err)
	}
}

func TestErrors(t *testing.T) {
	r := newTestRepo(t)
	if err := r.Prepare(); err != nil {
		t.Fatal(err)
	}

	// Un chemin illisible donne un snapshot incomplet, pas un échec.
	src := t.TempDir()
	write(t, filepath.Join(src, "ok"), "ok")
	write(t, filepath.Join(src, "secret"), "x")
	if err := os.Chmod(filepath.Join(src, "secret"), 0); err != nil {
		t.Fatal(err)
	}
	if os.Getuid() != 0 {
		var logged []string
		r.Log = func(l string) { logged = append(logged, l) }
		sum, err := r.Backup([]string{src}, nil, nil, nil)
		if !errors.Is(err, ErrIncomplete) || sum.SnapshotID == "" {
			t.Errorf("fichier illisible : %+v %v", sum, err)
		}
		// L'erreur JSON de restic est rendue lisible : chemin, puis message.
		want := filepath.Join(src, "secret") + ": "
		if !slices.ContainsFunc(logged, func(l string) bool { return strings.HasPrefix(l, want) }) {
			t.Errorf("stderr journalisé : %q", logged)
		}
		r.Log = nil
	}

	// Un mauvais mot de passe ne doit jamais mener à un init.
	r.Password = "wrong"
	err := r.Prepare()
	var resticErr *Error
	if !errors.As(err, &resticErr) || resticErr.Stderr == "" {
		t.Errorf("mauvais mot de passe : %v", err)
	}
}
