package backup

import (
	"archive/zip"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/ProtonMail/gopenpgp/v3/crypto"
	"github.com/mgarnier-home/utils/common"
	"github.com/mgarnier-home/utils/logger"
)

// writeArchive zippe folderPath et le chiffre à la volée pour publicKey dans w : rien n'est écrit sur le disque.
// progress reçoit les octets source lus ; le retour est le nombre de fichiers archivés.
func writeArchive(w io.Writer, folderPath string, publicKey *crypto.Key, progress func(readBytes int64)) (int, error) {
	encHandle, err := crypto.PGP().Encryption().Recipient(publicKey).New()
	if err != nil {
		return 0, fmt.Errorf("failed to create encryption handle: %w", err)
	}
	encWriter, err := encHandle.EncryptingWriter(w, crypto.Auto)
	if err != nil {
		return 0, fmt.Errorf("failed to create encrypting writer: %w", err)
	}

	zipWriter := zip.NewWriter(encWriter)
	files := 0
	readBytes := int64(0)

	err = filepath.Walk(folderPath, func(filePath string, info os.FileInfo, err error) error {
		if err != nil {
			return fmt.Errorf("failed to walk through folder: %w", err)
		}

		if info.Mode()&os.ModeSymlink != 0 {
			logger.Debugf("Skipping symlink: %s", filePath)
			return nil
		}

		header, err := zip.FileInfoHeader(info)
		if err != nil {
			return fmt.Errorf("failed to create zip header: %w", err)
		}

		header.Name, _ = filepath.Rel(filepath.Clean(folderPath), filePath)
		if info.IsDir() {
			header.Name += "/"
		} else {
			header.Method = zip.Deflate
		}

		writer, err := zipWriter.CreateHeader(header)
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
			readBytes += int64(written)
			if progress != nil {
				progress(readBytes)
			}
		})
		if err != nil {
			return fmt.Errorf("failed to write %s to archive: %w", filePath, err)
		}
		files++
		return nil
	})
	if err != nil {
		return files, err
	}

	// Close écrit l'index du zip : sans lui, l'archive est illisible.
	if err := zipWriter.Close(); err != nil {
		return files, fmt.Errorf("failed to finalize zip: %w", err)
	}
	// Close écrit la fin du message chiffré : son erreur signale une archive tronquée.
	if err := encWriter.Close(); err != nil {
		return files, fmt.Errorf("failed to finalize encryption: %w", err)
	}

	return files, nil
}
