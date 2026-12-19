package external

import (
	"bytes"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mgarnier-home/utils/logger"
	"github.com/pkg/sftp"
	"mgarnier11.fr/go/autosaver/config"
)

func TestMain(m *testing.M) {
	logger.InitAppLogger("TEST")
	os.Exit(m.Run())
}

func TestDeleteOldFolders(t *testing.T) {
	config.Config = &config.AppEnvConfig{AppConfig: &config.AppConfigFile{KeepDuration: 14}}

	now := time.Now()
	day := func(t time.Time) string { return t.Format("2006-01-02") }
	// Premier du mois situé entre 60 et 90 jours dans le passé : au-delà de KeepDuration, en deçà d'un an.
	twoMonthsAgo := now.AddDate(0, 0, -60)
	firstOfMonth := time.Date(twoMonthsAgo.Year(), twoMonthsAgo.Month(), 1, 0, 0, 0, 0, time.UTC)

	dirs := map[string]bool{ // nom -> doit être conservé
		day(now.AddDate(0, 0, -3)):         true,  // récent
		day(firstOfMonth):                  true,  // mensuelle de moins d'un an
		day(firstOfMonth.AddDate(0, 0, 1)): false, // trop vieille, pas un premier du mois
		day(time.Date(now.Year()-2, now.Month(), 1, 0, 0, 0, 0, time.UTC)): false, // mensuelle de plus d'un an
		"not-a-date": true,
	}

	root := t.TempDir()
	for name := range dirs {
		if err := os.Mkdir(filepath.Join(root, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// Un fichier au nom de date ancienne n'est pas un dossier de sauvegarde : il reste.
	oldFile := day(now.AddDate(-2, 0, 2))
	if err := os.WriteFile(filepath.Join(root, oldFile), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	dirs[oldFile] = true

	if err := deleteOldFolders(osReadDir, os.RemoveAll, root); err != nil {
		t.Fatalf("deleteOldFolders: %v", err)
	}

	for name, keep := range dirs {
		_, err := os.Stat(filepath.Join(root, name))
		if exists := err == nil; exists != keep {
			t.Errorf("%s : présent=%v, attendu=%v", name, exists, keep)
		}
	}
}

func TestDeleteOldFoldersMissingDir(t *testing.T) {
	config.Config = &config.AppEnvConfig{AppConfig: &config.AppConfigFile{KeepDuration: 14}}

	if err := deleteOldFolders(osReadDir, os.RemoveAll, filepath.Join(t.TempDir(), "absent")); err == nil {
		t.Fatal("erreur attendue pour un dossier inexistant")
	}
}

func osReadDir(path string) ([]os.FileInfo, error) {
	//function to cast os.ReadDir to os.FileInfo
	// os.ReadDir returns a slice of os.DirEntry, we need to convert it to []os.FileInfo
	dirs, err := os.ReadDir(path)
	if err != nil {
		return nil, err
	}

	var fileInfos []os.FileInfo
	for _, dir := range dirs {
		info, err := dir.Info()
		if err != nil {
			return nil, err
		}
		fileInfos = append(fileInfos, info)
	}
	return fileInfos, nil
}

func newMemSFTPClient(t *testing.T) *sftp.Client {
	clientConn, serverConn := net.Pipe()
	server := sftp.NewRequestServer(serverConn, sftp.InMemHandler())
	go server.Serve()
	client, err := sftp.NewClientPipe(clientConn, clientConn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close(); server.Close() })
	return client
}

func TestStreamToRemote(t *testing.T) {
	client := newMemSFTPClient(t)
	content := bytes.Repeat([]byte("0123456789"), 100_000) // plusieurs paquets SFTP

	sent, err := streamToRemote(client, "/archive.part", func(w io.Writer) error {
		_, err := w.Write(content)
		return err
	})
	if err != nil {
		t.Fatalf("streamToRemote: %v", err)
	}
	if sent != int64(len(content)) {
		t.Errorf("%d octets envoyés, %d attendus", sent, len(content))
	}

	f, err := client.Open("/archive.part")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	got, err := io.ReadAll(f)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, content) {
		t.Error("contenu distant différent")
	}
}

// Une erreur de l'archivage doit remonter telle quelle et ne pas bloquer l'envoi.
func TestStreamToRemoteWriteError(t *testing.T) {
	client := newMemSFTPClient(t)
	boom := errors.New("disque illisible")

	_, err := streamToRemote(client, "/archive.part", func(w io.Writer) error {
		if _, err := w.Write([]byte("début")); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("erreur %v, %v attendue", err, boom)
	}
}
