package backup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"slices"
	"sync/atomic"
	"time"

	"github.com/mgarnier-home/utils/common"
	httputils "github.com/mgarnier-home/utils/http"
	"github.com/mgarnier-home/utils/logger"
	"github.com/mgarnier-home/utils/ntfy"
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
	Warnings     []string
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
		} else {
			logger.Infof("Successfully saved")
		}

		title, message, tags := notification(appConfig.FileName, sum, err)
		if err := ntfy.SendNotification(title, message, tags); err != nil {
			logger.Errorf("Failed to send ntfy notification: %s", err)
		}
	}()

	return true
}

// job est une sauvegarde en cours.
type job struct {
	cfg   *config.AppConfigFile
	stack stackAction
	rec   *stats.Store
	sum   *summary
}

func (j *job) warn(msg string) {
	logger.Warnf("%s", msg)
	j.sum.Warnings = append(j.sum.Warnings, msg)
	j.rec.Warn(msg)
}

func (j *job) excluded(rel string) bool {
	return slices.ContainsFunc(j.cfg.Exclude, func(e string) bool { return config.Within(rel, e) })
}

// fill copie d'abord les dossiers de stops, chacun stack arrêtée, puis le reste, et termine par
// RESTORE.md, qui connaît alors les alertes et les propriétaires relevés.
func (j *job) fill(a *archive) error {
	var copies []stoppedCopy
	for _, stop := range j.cfg.Stops {
		c, err := j.copyStopped(a, stop)
		copies = append(copies, c)
		if err != nil {
			return err
		}
	}

	_, err := a.addTree(j.cfg.BackupSrc, ".", func(rel string) bool {
		return j.excluded(rel) || slices.ContainsFunc(j.cfg.Stops, func(s config.StopConfig) bool { return rel == s.Path })
	})
	if err != nil {
		return err
	}

	return a.addFile("RESTORE.md", restoreDoc(j.cfg, j.sum.StartedAt, a, copies, j.sum.Warnings))
}

// sourceBytes est la taille à copier : backupSrc moins les exclusions, pour une progression juste.
func (j *job) sourceBytes() (int64, error) {
	size, err := common.GetDirSize(j.cfg.BackupSrc)
	if err != nil {
		return 0, err
	}
	for _, e := range j.cfg.Exclude {
		excluded, err := common.GetDirSize(filepath.Join(j.cfg.BackupSrc, e))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return 0, err
		}
		size -= excluded
	}
	return size, nil
}

func save(appConfig *config.AppConfigFile, rec *stats.Store, sum *summary) error {
	logger.Infof("Starting backup of %s", appConfig.BackupSrc)

	j := &job{cfg: appConfig, rec: rec, sum: sum, stack: orchestratorAction}
	// Une sauvegarde interrompue a pu laisser des stacks arrêtées.
	restartPending(j.stack, rec, j.warn)

	sourceBytes, err := j.sourceBytes()
	if err != nil {
		return fmt.Errorf("failed to get folder size: %w", err)
	}
	sum.SourceBytes = sourceBytes
	rec.SetSourceBytes(sourceBytes)

	lastPercent := 0.0
	progress := func(readBytes int64) {
		percent := float64(readBytes) / float64(max(sourceBytes, 1)) * 100
		rec.Progress(percent)
		if percent-lastPercent > 1 {
			lastPercent = percent
			logger.Infof("Backup progress: %d%%", int(percent))
		}
	}
	write := func(w io.Writer) error {
		// Tourne dans la goroutine de l'envoi : CopyToRemote attend sa fin avant de rendre la main.
		files, err := writeArchive(w, config.Config.PublicKey, progress, j.fill)
		sum.Files = files
		return err
	}

	sum.ArchiveBytes, err = external.CopyToRemote(appConfig.RemoteDest, appConfig.FileName+".gpg", write, rec)
	rec.SetArchiveBytes(sum.ArchiveBytes)
	return err
}

// orchestratorAction pilote les stacks par l'API d'orchestrator-cli.
func orchestratorAction(target config.StopConfig, action string) error {
	return external.StackAction(config.Config.OrchestratorURL, target, action)
}
