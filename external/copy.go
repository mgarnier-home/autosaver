package external

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"time"

	"github.com/mgarnier-home/utils/common"
	"github.com/mgarnier-home/utils/logger"
	sshutils "github.com/mgarnier-home/utils/ssh"
	"github.com/pkg/sftp"
	"mgarnier11.fr/go/autosaver/config"
	"mgarnier11.fr/go/autosaver/stats"
)

func createBackupFolder(
	stat func(string) (os.FileInfo, error),
	mkdirAll func(string, os.FileMode) error,
	dirPath string,
) error {
	_, err := stat(dirPath)
	if err != nil {
		if os.IsNotExist(err) {
			logger.Debugf("Creating directory %s", dirPath)
			err = mkdirAll(dirPath, os.ModePerm)
			if err != nil {
				return fmt.Errorf("failed to create directory %s: %w", dirPath, err)
			}
		} else {
			return fmt.Errorf("failed to stat directory %s: %w", dirPath, err)
		}
	}
	return nil
}

func deleteOldFolders(
	readDir func(string) ([]os.FileInfo, error),
	removeAll func(string) error,
	dirPath string,
) error {
	directories, err := readDir(dirPath)
	if err != nil {
		return fmt.Errorf("failed to read directory %s: %w", dirPath, err)
	}

	dateRegex := regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

	logger.Infof("Checking %d directories in %s", len(directories), dirPath)

	for _, dir := range directories {
		if dir.IsDir() {
			// check if the dir name corresponds to the date format	using a regex
			dirName := dir.Name()
			if dateRegex.MatchString(dirName) {
				//check if the dir is older than 14 days
				dirDate, err := time.Parse("2006-01-02", dirName)
				if err != nil {
					return fmt.Errorf("failed to parse directory name %s as date: %w", dirName, err)
				}

				daysToKeep := time.Duration(config.Config.AppConfig.KeepDuration) * 24 * time.Hour
				_1year := 365 * 24 * time.Hour

				// delete the directory if it is older than 14 days and not the first day of the month, delete if it is older than 1 year
				if time.Since(dirDate) > daysToKeep && dirDate.Day() != 1 || time.Since(dirDate) > _1year {
					// delete the directory
					err = removeAll(filepath.Join(dirPath, dirName))
					logger.Infof("Deleting directory %s", dirName)
					if err != nil {
						return fmt.Errorf("failed to remove directory %s: %w", dirName, err)
					}
				}
			}
		}
	}

	return nil
}

// CopyToRemote envoie sur la destination ce que write écrit, sans passer par le disque local.
// L'archive est écrite sous un nom en .part puis renommée : un envoi interrompu ne laisse jamais
// d'archive tronquée sous le nom final. Le retour est la taille de l'archive envoyée.
func CopyToRemote(remoteDest *config.RemoteDestConfig, fileName string, write func(io.Writer) error, rec *stats.Store) (int64, error) {
	rec.Step("upload")
	logger.Infof("Streaming backup to remote dest")

	sshClient, err := sshutils.GetSSHClient(
		remoteDest.SSHUser,
		remoteDest.SSHHost,
		strconv.Itoa(remoteDest.SSHPort),
		config.Config.SSHPrivateKey,
	)
	if err != nil {
		return 0, fmt.Errorf("failed to get SSH client: %w", err)
	}
	defer sshClient.Close()

	logger.Infof("Connected to remote dest")

	sftpClient, err := sftp.NewClient(sshClient)
	if err != nil {
		return 0, fmt.Errorf("failed to create SFTP client: %w", err)
	}
	defer sftpClient.Close()

	dayDir := filepath.Join(remoteDest.SSHPath, common.GetDateOfDay())
	err = createBackupFolder(
		sftpClient.Stat,
		func(path string, perm os.FileMode) error {
			return sftpClient.MkdirAll(path)
		},
		"./"+dayDir,
	)
	if err != nil {
		return 0, fmt.Errorf("failed to create backup folder: %w", err)
	}

	finalPath := filepath.Join(dayDir, filepath.Base(fileName))
	partPath := finalPath + ".part"

	archiveBytes, err := streamToRemote(sftpClient, partPath, write)
	if err != nil {
		if rmErr := sftpClient.Remove(partPath); rmErr != nil && !os.IsNotExist(rmErr) {
			logger.Errorf("Failed to remove partial archive %s: %s", partPath, rmErr)
		}
		return archiveBytes, fmt.Errorf("failed to copy backup: %w", err)
	}

	// Rename SFTP n'écrase pas : une archive du même jour (deuxième /run) est retirée d'abord.
	if err := sftpClient.Remove(finalPath); err != nil && !os.IsNotExist(err) {
		return archiveBytes, fmt.Errorf("failed to remove previous archive %s: %w", finalPath, err)
	}
	if err := sftpClient.Rename(partPath, finalPath); err != nil {
		return archiveBytes, fmt.Errorf("failed to rename %s: %w", partPath, err)
	}

	logger.Infof("Successfully copied backup to remote dest")

	// Après l'envoi seulement : une série d'échecs ne doit pas effacer les sauvegardes existantes.
	rec.Step("cleanup")
	err = deleteOldFolders(
		sftpClient.ReadDir,
		sftpClient.RemoveAll,
		remoteDest.SSHPath,
	)
	if err != nil {
		return archiveBytes, fmt.Errorf("failed to delete old folders: %w", err)
	}

	return archiveBytes, nil
}

// streamToRemote fait tourner write dans une goroutine reliée par un pipe à l'envoi SFTP.
// ReadFromWithConcurrency garde plusieurs écritures en vol : le débit ne dépend pas de la latence.
func streamToRemote(sftpClient *sftp.Client, remotePath string, write func(io.Writer) error) (int64, error) {
	remote, err := sftpClient.Create(remotePath)
	if err != nil {
		return 0, fmt.Errorf("failed to create %s: %w", remotePath, err)
	}
	defer remote.Close()

	pr, pw := io.Pipe()
	writeDone := make(chan struct{})
	go func() {
		defer close(writeDone)
		// L'erreur de write devient celle de la lecture : c'est elle que l'envoi renvoie.
		pw.CloseWithError(write(pw))
	}()

	sent, err := remote.ReadFromWithConcurrency(pr, 0)
	// Débloque write si l'envoi a échoué, puis attend qu'il ait lâché les fichiers source.
	pr.CloseWithError(err)
	<-writeDone
	if err != nil {
		return sent, err
	}

	// Close confirme les dernières écritures : son erreur signale une archive incomplète.
	return sent, remote.Close()
}
