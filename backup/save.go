package backup

import (
	"context"
	"fmt"
	"io"
	"sync/atomic"
	"time"

	"github.com/mgarnier-home/utils/common"
	httputils "github.com/mgarnier-home/utils/http"
	"github.com/mgarnier-home/utils/logger"
	"mgarnier11.fr/go/autosaver/config"
	"mgarnier11.fr/go/autosaver/external"
	"mgarnier11.fr/go/autosaver/stats"
)

type Execution struct {
	Success       bool
	Duration      time.Duration
	TimeFormatted string
}

var running atomic.Bool

// LastExecution reste nil tant qu'aucune sauvegarde n'a tourné depuis le démarrage.
var LastExecution atomic.Pointer[Execution]

// Stats est ouvert par main avant le démarrage du serveur.
var Stats *stats.Store

// summary rassemble ce que les notifications affichent d'une sauvegarde.
type summary struct {
	StartedAt    time.Time
	Duration     time.Duration
	SourceBytes  int64
	ArchiveBytes int64
	Files        int
	Step         string  // étape atteinte, renseignée en cas d'échec
	Percent      float64 // progression de cette étape
}

func RunSave(appConfig *config.AppConfigFile) bool {
	// CompareAndSwap : deux /run simultanés ne peuvent pas lancer deux sauvegardes sur le même fichier.
	if !running.CompareAndSwap(false, true) {
		return false
	}

	go func() {
		ctx, cancel := context.WithCancel(context.Background())

		defer func() {
			running.Store(false)
			cancel()
		}()

		if appConfig.KeepAliveUrl != "" {
			logger.Infof("Starting keep alive url: %s", appConfig.KeepAliveUrl)
			go common.RunPeriodic(ctx, 30*time.Second, func() {
				logger.Infof("Running keep alive request to %s", appConfig.KeepAliveUrl)
				err := httputils.GetRequest(appConfig.KeepAliveUrl)

				if err != nil {
					logger.Errorf("Failed to send keep alive request: %s", err)
				} else {
					logger.Infof("Keep alive request sent successfully")
				}
			})
		}

		sum := &summary{StartedAt: time.Now()}

		Stats.Start()
		err := save(appConfig, Stats, sum)
		// Lu avant Finish, qui efface la progression de l'exécution en cours.
		if progress := Stats.Snapshot().Progress; progress != nil {
			sum.Step, sum.Percent = progress.Step, progress.Percent
		}
		Stats.Finish(err)

		sum.Duration = time.Since(sum.StartedAt)
		execution := &Execution{
			Success:       err == nil,
			Duration:      sum.Duration,
			TimeFormatted: sum.Duration.Round(time.Second).String(),
		}
		LastExecution.Store(execution)

		if err != nil {
			logger.Errorf("Failed to save: %s in %s", err, execution.TimeFormatted)

			mailErr := external.SendMail(
				appConfig.Mail,
				appConfig.Mail.ErrorTo,
				fmt.Sprintf("Error for %s of %s", appConfig.FileName, common.GetDateOfDay()),
				fmt.Sprintf("Error: %s", err),
			)
			if mailErr != nil {
				logger.Errorf("Failed to send mail: %s", mailErr)
			}
		} else {
			logger.Infof("Successfully saved")
		}

		title, message, tags := notification(appConfig.FileName, sum, err)
		if err := external.SendNotification(title, message, tags); err != nil {
			logger.Errorf("Failed to send ntfy notification: %s", err)
		}
	}()

	return true
}

func save(appConfig *config.AppConfigFile, rec *stats.Store, sum *summary) error {
	logger.Infof("Starting backup of %s", appConfig.BackupSrc)

	sourceBytes, err := common.GetDirSize(appConfig.BackupSrc)
	if err != nil {
		return fmt.Errorf("failed to get folder size: %w", err)
	}
	sum.SourceBytes = sourceBytes
	rec.SetSourceBytes(sourceBytes)

	password, err := common.GenerateRandomString(20)
	if err != nil {
		return fmt.Errorf("failed to generate password: %w", err)
	}

	err = external.SendMail(
		appConfig.Mail,
		appConfig.Mail.InfoTo,
		fmt.Sprintf("Infos for %s of %s", appConfig.FileName, common.GetDateOfDay()),
		fmt.Sprintf("Archive password is : %s", password),
	)
	if err != nil {
		logger.Errorf("Failed to send mail: %s", err)
	}

	lastPercent := 0.0
	write := func(w io.Writer) error {
		// Tourne dans la goroutine de l'envoi : CopyToRemote attend sa fin avant de rendre la main.
		files, err := writeArchive(w, appConfig.BackupSrc, password, func(readBytes int64) {
			percent := float64(readBytes) / float64(max(sourceBytes, 1)) * 100
			rec.Progress(percent)
			if percent-lastPercent > 1 {
				lastPercent = percent
				logger.Infof("Backup progress: %d%%", int(percent))
			}
		})
		sum.Files = files
		return err
	}

	sum.ArchiveBytes, err = external.CopyToRemote(appConfig.RemoteDest, appConfig.FileName+".gpg", write, rec)
	rec.SetArchiveBytes(sum.ArchiveBytes)
	return err
}
