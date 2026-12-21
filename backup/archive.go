package backup

import (
	"archive/zip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/ProtonMail/gopenpgp/v3/crypto"
	"github.com/mgarnier-home/utils/common"
	"github.com/mgarnier-home/utils/logger"
)

// archive est le zip en cours d'écriture ; fill y ajoute arborescences et fichiers.
type archive struct {
	zip       *zip.Writer
	files     int
	readBytes int64
	progress  func(readBytes int64)
}

// tree décrit une arborescence copiée : le zip ne garde pas les propriétaires, RESTORE.md les rend.
type tree struct {
	UID, GID     uint32
	OtherOwners  int // entrées dont le propriétaire diffère de celui de la racine
	ownerIsKnown bool
}

// writeArchive chiffre à la volée pour publicKey, dans w, le zip que remplit fill : rien n'est
// écrit sur le disque. progress reçoit les octets source lus ; le retour est le nombre de fichiers
// archivés.
func writeArchive(w io.Writer, publicKey *crypto.Key, progress func(readBytes int64), fill func(*archive) error) (int, error) {
	encHandle, err := crypto.PGP().Encryption().Recipient(publicKey).New()
	if err != nil {
		return 0, fmt.Errorf("failed to create encryption handle: %w", err)
	}
	encWriter, err := encHandle.EncryptingWriter(w, crypto.Auto)
	if err != nil {
		return 0, fmt.Errorf("failed to create encrypting writer: %w", err)
	}

	a := &archive{zip: zip.NewWriter(encWriter), progress: progress}
	if err := fill(a); err != nil {
		return a.files, err
	}

	// Close écrit l'index du zip : sans lui, l'archive est illisible.
	if err := a.zip.Close(); err != nil {
		return a.files, fmt.Errorf("failed to finalize zip: %w", err)
	}
	// Close écrit la fin du message chiffré : son erreur signale une archive tronquée.
	if err := encWriter.Close(); err != nil {
		return a.files, fmt.Errorf("failed to finalize encryption: %w", err)
	}

	return a.files, nil
}

// addTree copie root/rel dans le zip, sous des noms relatifs à root. skip reçoit chaque chemin
// relatif à root, sauf celui de départ : true l'écarte, dossier compris.
func (a *archive) addTree(root, rel string, skip func(rel string) bool) (tree, error) {
	var t tree
	start := filepath.Join(root, rel)

	err := filepath.Walk(start, func(filePath string, info os.FileInfo, err error) error {
		if err != nil {
			return fmt.Errorf("failed to walk through folder: %w", err)
		}

		name, _ := filepath.Rel(filepath.Clean(root), filePath)
		if filePath != start && skip != nil && skip(name) {
			logger.Debugf("Skipping %s", filePath)
			if info.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}

		if info.Mode()&os.ModeSymlink != 0 {
			logger.Debugf("Skipping symlink: %s", filePath)
			return nil
		}

		if st, ok := info.Sys().(*syscall.Stat_t); ok {
			if filePath == start {
				t.UID, t.GID, t.ownerIsKnown = st.Uid, st.Gid, true
			} else if st.Uid != t.UID || st.Gid != t.GID {
				t.OtherOwners++
			}
		}

		header, err := zip.FileInfoHeader(info)
		if err != nil {
			return fmt.Errorf("failed to create zip header: %w", err)
		}
		header.Name = filepath.ToSlash(name)
		if info.IsDir() {
			header.Name += "/"
		} else {
			header.Method = zip.Deflate
		}

		writer, err := a.zip.CreateHeader(header)
		if err != nil {
			return fmt.Errorf("failed to create zip writer: %w", err)
		}

		if info.IsDir() {
			return nil
		}

		file, err := os.Open(filePath)
		if err != nil {
			return fmt.Errorf("failed to open file: %w", err)
		}
		defer file.Close()

		_, err = common.CopyWithProgress(writer, file, func(written int, _ int64) {
			a.readBytes += int64(written)
			if a.progress != nil {
				a.progress(a.readBytes)
			}
		})
		if err != nil {
			return fmt.Errorf("failed to write %s to archive: %w", filePath, err)
		}
		a.files++
		return nil
	})
	return t, err
}

// addFile ajoute un fichier produit par autosaver (RESTORE.md) ; il ne compte pas dans files.
func (a *archive) addFile(name string, content []byte) error {
	writer, err := a.zip.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate, Modified: time.Now()})
	if err != nil {
		return fmt.Errorf("failed to create zip entry %s: %w", name, err)
	}
	_, err = writer.Write(content)
	return err
}
