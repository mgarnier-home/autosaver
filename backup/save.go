package backup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/mgarnier-home/utils/common"
	httputils "github.com/mgarnier-home/utils/http"
	"github.com/mgarnier-home/utils/logger"
	"github.com/mgarnier-home/utils/ntfy"
	"mgarnier11.fr/go/autosaver/config"
	"mgarnier11.fr/go/autosaver/external"
	"mgarnier11.fr/go/autosaver/restic"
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
	StartedAt   time.Time
	Duration    time.Duration
	SourceBytes int64 // octets lus par restic
	SentBytes   int64 // octets envoyés au dépôt, après déduplication et compression
	Files       int64
	Snapshots   int
	Warnings    []string
}

// repository est ce que la sauvegarde demande au dépôt : *restic.Repo, ou un faux dans les tests.
type repository interface {
	Prepare() error
	Backup(paths, excludes, tags []string, progress func(percent float64)) (restic.Summary, error)
	BackupFile(name string, content []byte, tags []string) (restic.Summary, error)
	Forget(daily, monthly int) error
	Prune() error
	Check(subset string) error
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

		title, message, tags := notification(appConfig.Host, sum, err)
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
	repo  repository
	rec   *stats.Store
	sum   *summary
}

// stepError arrête la sauvegarde à une étape ; les autres erreurs (un snapshot raté) la laissent
// continuer.
type stepError struct {
	step string
	err  error
}

func (e *stepError) Error() string { return e.err.Error() }
func (e *stepError) Unwrap() error { return e.err }

func (j *job) warn(msg string) {
	logger.Warnf("%s", msg)
	j.sum.Warnings = append(j.sum.Warnings, msg)
	j.rec.Warn(msg)
}

func (j *job) step(name string, fn func() error) error {
	j.rec.Step(name)
	if err := fn(); err != nil {
		return &stepError{step: name, err: err}
	}
	return nil
}

func (j *job) abs(rel string) string { return filepath.Join(j.cfg.BackupSrc, rel) }

func (j *job) excludes() []string {
	var e []string
	for _, rel := range j.cfg.Exclude {
		e = append(e, j.abs(rel))
	}
	return e
}

// run sauvegarde les dossiers de stops, chacun stack arrêtée, puis le reste, puis RESTORE.md, qui
// cite alors les snapshots de la nuit. Un snapshot raté n'arrête pas les suivants.
func (j *job) run() error {
	// Une sauvegarde interrompue a pu laisser des stacks arrêtées.
	restartPending(j.stack, j.rec, j.warn)

	// Avant tout arrêt de stack : un dépôt injoignable ne doit couper aucune appli.
	if err := j.step("prepare", j.repo.Prepare); err != nil {
		return err
	}

	paris := j.sum.StartedAt.In(parisLocation)
	tag := "run-" + paris.Format("2006-01-02-1504")
	var failed []error

	j.rec.Step("stops")
	var stopped []stoppedSnapshot
	for _, stop := range j.cfg.Stops {
		s := j.backupStopped(stop, tag)
		stopped = append(stopped, s)
		if s.Err != nil {
			failed = append(failed, fmt.Errorf("%s : %w", stop.Label(), s.Err))
		}
	}

	j.rec.Step("backup")
	excludes := j.excludes()
	for _, s := range j.cfg.Stops {
		for _, p := range s.Paths {
			excludes = append(excludes, j.abs(p))
		}
	}
	var rest snapshotResult
	rest.ID, rest.Err = j.backup([]string{j.cfg.BackupSrc}, excludes, tag, "reste")
	if rest.Err != nil {
		failed = append(failed, fmt.Errorf("reste : %w", rest.Err))
	}

	err := j.step("restoreDoc", func() error {
		doc := restoreDoc(j.cfg, j.sum.StartedAt, tag, stopped, rest, j.sum.Warnings)
		_, err := j.repo.BackupFile("RESTORE.md", doc, []string{tag, "restore-doc"})
		return err
	})
	if err == nil {
		err = j.step("forget", func() error { return j.repo.Forget(j.cfg.Retention.Daily, j.cfg.Retention.Monthly) })
	}
	if err == nil && paris.Weekday() == time.Sunday {
		err = j.step("prune", j.repo.Prune)
		if err == nil {
			err = j.step("check", j.check)
		}
	}
	return errors.Join(append(failed, err)...)
}

// backup fait un snapshot et rend son identifiant. Des fichiers illisibles donnent une alerte, pas
// un échec : le snapshot existe.
func (j *job) backup(paths, excludes []string, tags ...string) (string, error) {
	logger.Infof("Backing up %s", strings.Join(paths, ", "))
	sum, err := j.repo.Backup(paths, excludes, tags, j.rec.Progress)
	if errors.Is(err, restic.ErrIncomplete) {
		j.warn(fmt.Sprintf("%s : fichiers illisibles : %v", strings.Join(paths, ", "), err))
		err = nil
	}
	if err != nil {
		return "", err
	}
	j.sum.SourceBytes += sum.TotalBytesProcessed
	j.sum.SentBytes += sum.DataAddedPacked
	j.sum.Files += sum.TotalFilesProcessed
	j.sum.Snapshots++
	j.rec.SetSourceBytes(j.sum.SourceBytes)
	j.rec.SetArchiveBytes(j.sum.SentBytes)
	return sum.SnapshotID, nil
}

// check relit chaque dimanche un douzième des données, un autre chaque semaine : tout le dépôt est
// relu en douze semaines. Un échec signale des données abîmées : il a sa propre alerte.
func (j *job) check() error {
	err := j.repo.Check(checkSubset(j.sum.StartedAt))
	if err != nil {
		title := "Dépôt restic de " + j.cfg.Host + " à vérifier"
		message := fmt.Sprintf("restic check a échoué : %v\nÀ lancer : restic check --read-data", err)
		if err := sendNotification(title, message, "rotating_light"); err != nil {
			logger.Errorf("Failed to send ntfy notification: %s", err)
		}
	}
	return err
}

// checkSubset compte les semaines depuis l'epoch, pas les semaines ISO : la fraction avance de 1
// chaque dimanche, même au changement d'année.
func checkSubset(t time.Time) string {
	week := t.Unix() / (7 * 24 * 3600)
	return fmt.Sprintf("%d/12", week%12+1)
}

func save(cfg *config.AppConfigFile, rec *stats.Store, sum *summary) error {
	logger.Infof("Starting backup of %s", cfg.BackupSrc)
	repo, err := newRepo(cfg)
	if err != nil {
		return &stepError{step: "prepare", err: err}
	}
	j := &job{cfg: cfg, stack: orchestratorAction, repo: repo, rec: rec, sum: sum}
	return j.run()
}

// newRepo prépare l'accès SFTP de restic : la clé SSH est écrite hors de /config, la clé d'hôte
// de la storage box est retenue dans /config au premier contact puis vérifiée.
func newRepo(cfg *config.AppConfigFile) (*restic.Repo, error) {
	keyFile := filepath.Join(os.TempDir(), "autosaver-ssh-key")
	// Une valeur d'env sur une ligne peut garder ses \n littéraux ; ssh exige un saut de ligne final.
	key := strings.TrimRight(strings.ReplaceAll(config.Config.SSHPrivateKey, `\n`, "\n"), "\n") + "\n"
	if err := os.WriteFile(keyFile, []byte(key), 0o600); err != nil {
		return nil, fmt.Errorf("failed to write SSH key: %w", err)
	}
	knownHosts := filepath.Join(filepath.Dir(config.Config.ConfigFilePath), "known_hosts")
	return &restic.Repo{
		Repository: cfg.Repository.URL(),
		Password:   config.Config.ResticPassword,
		Host:       cfg.Host,
		Options: []string{"-o", "sftp.args=-i " + keyFile + " -o UserKnownHostsFile=" + knownHosts +
			" -o StrictHostKeyChecking=accept-new -o BatchMode=yes -o LogLevel=ERROR"},
	}, nil
}

// orchestratorAction pilote les stacks par l'API d'orchestrator-cli.
func orchestratorAction(target config.StopConfig, action string) error {
	return external.StackAction(config.Config.OrchestratorURL, target, action)
}
