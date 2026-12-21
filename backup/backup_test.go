package backup

import (
	"archive/zip"
	"bytes"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/ProtonMail/gopenpgp/v3/crypto"
	"github.com/mgarnier-home/utils/logger"
)

func TestMain(m *testing.M) {
	logger.InitAppLogger("TEST")
	os.Exit(m.Run())
}

// Une sauvegarde n'a de valeur que si on sait la relire : zip chiffré en flux, puis l'inverse.
func TestZipEncryptRoundTrip(t *testing.T) {
	src := t.TempDir()
	files := map[string]string{
		"a.txt":            "contenu a",
		"sub/b.txt":        "contenu b",
		"sub/deep/c.bin":   string([]byte{0, 1, 2, 255}),
		"sub/empty-file":   "",
		"other/large.data": string(make([]byte, 1<<20)),
	}
	for name, content := range files {
		path := filepath.Join(src, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(src, "a.txt"), filepath.Join(src, "link")); err != nil {
		t.Fatal(err)
	}

	privateKey, err := crypto.PGP().KeyGeneration().AddUserId("test", "test@example.com").New().GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	publicKey, err := privateKey.ToPublic()
	if err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	var lastRead int64
	nFiles, err := writeArchive(&out, publicKey, func(readBytes int64) { lastRead = readBytes }, func(a *archive) error {
		_, err := a.addTree(src, ".", nil)
		return err
	})
	if err != nil {
		t.Fatalf("writeArchive: %v", err)
	}
	contentBytes := 0
	for _, content := range files {
		contentBytes += len(content)
	}
	if lastRead != int64(contentBytes) {
		t.Errorf("progression finale %d octets, %d attendus", lastRead, contentBytes)
	}
	if nFiles != len(files) {
		t.Errorf("%d fichiers comptés, %d attendus", nFiles, len(files))
	}

	dec, err := crypto.PGP().Decryption().DecryptionKey(privateKey).New()
	if err != nil {
		t.Fatal(err)
	}
	decrypted, err := dec.Decrypt(out.Bytes(), crypto.Auto)
	if err != nil {
		t.Fatalf("déchiffrement: %v", err)
	}

	zr, err := zip.NewReader(bytes.NewReader(decrypted.Bytes()), int64(len(decrypted.Bytes())))
	if err != nil {
		t.Fatal(err)
	}

	got := map[string]string{}
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		content, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		got[f.Name] = string(content)
	}

	if _, ok := got["link"]; ok {
		t.Error("le lien symbolique ne doit pas être archivé")
	}
	for name, want := range files {
		if got[name] != want {
			t.Errorf("%s : contenu différent après dézippage", name)
		}
	}
	if len(got) != len(files) {
		t.Errorf("%d fichiers dans le zip, %d attendus", len(got), len(files))
	}
}
