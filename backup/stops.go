package backup

import (
	"fmt"
	"time"

	"github.com/mgarnier-home/utils/logger"
	"github.com/mgarnier-home/utils/ntfy"
	"mgarnier11.fr/go/autosaver/config"
	"mgarnier11.fr/go/autosaver/stats"
)

// stackAction lance stop ou start sur une stack ; remplacé dans les tests.
type stackAction func(target config.StopConfig, action string) error

// Remplaçables dans les tests.
var (
	startAttempts    = 3
	startRetryDelay  = 30 * time.Second
	sendNotification = ntfy.SendNotification
)

// snapshotResult est un snapshot de la nuit : son identifiant, ou l'erreur qui l'a empêché.
type snapshotResult struct {
	ID  string
	Err error
}

// stoppedSnapshot est ce que RESTORE.md dit d'une entrée de stops.
type stoppedSnapshot struct {
	snapshotResult
	Stop    config.StopConfig
	HotCopy string // erreur de l'arrêt : sauvegardé pendant que l'appli tournait
}

// backupStopped sauvegarde stop.Paths stack arrêtée. La stack est relancée même si l'arrêt ou le
// snapshot échouent : l'arrêt a pu réussir en partie.
func (j *job) backupStopped(stop config.StopConfig, tag string) stoppedSnapshot {
	result := stoppedSnapshot{Stop: stop}

	j.rec.AddPendingStart(stop)
	stopAt := time.Now()
	if err := j.stack(stop, "stop"); err != nil {
		result.HotCopy = err.Error()
		j.warn(fmt.Sprintf("%s : arrêt impossible, sauvegarde à chaud : %s", stop.Label(), err))
	} else {
		logger.Infof("Stopped %s in %s", stop.Label(), since(stopAt))
	}

	var paths []string
	for _, p := range stop.Paths {
		paths = append(paths, j.abs(p))
	}
	snap, err := j.backup(stop.Label(), paths, j.excludes(), tag, "stop")
	result.ID, result.Err = snap.ID, err

	if startStack(stop, j.stack, j.rec, j.warn) {
		logger.Infof("Started %s, down for %s", stop.Label(), since(stopAt))
	}
	snap.DowntimeSeconds = int64(since(stopAt) / time.Second)
	snap.HotCopy = result.HotCopy != ""
	j.rec.AddSnapshot(snap)
	return result
}

// startStack relance target avec plusieurs essais. En cas d'échec, target reste dans les
// PendingStarts (retentée au prochain démarrage ou à la prochaine sauvegarde) et une alerte part.
func startStack(target config.StopConfig, stack stackAction, rec *stats.Store, warn func(string)) bool {
	var err error
	for attempt := 1; attempt <= startAttempts; attempt++ {
		if attempt > 1 {
			time.Sleep(startRetryDelay)
		}
		logger.Infof("Starting %s (attempt %d/%d)", target.Label(), attempt, startAttempts)
		if err = stack(target, "start"); err == nil {
			rec.RemovePendingStart(target)
			return true
		}
		logger.Errorf("Failed to start %s: %s", target.Label(), err)
	}

	if warn != nil {
		warn(fmt.Sprintf("%s : relance impossible : %s", target.Label(), err))
	}
	title, message := stackDownAlert(target, err)
	if err := sendNotification(title, message, "rotating_light"); err != nil {
		logger.Errorf("Failed to send ntfy notification: %s", err)
	}
	return false
}

func stackDownAlert(target config.StopConfig, err error) (title, message string) {
	command := fmt.Sprintf("orchestrator-cli %s %s start", target.Stack, target.Host)
	if target.Service != "" {
		command += " --service " + target.Service
	}
	return "Stack " + target.Label() + " arrêtée",
		fmt.Sprintf("Autosaver n'a pas pu la relancer après la sauvegarde.\nErreur : %s\nÀ lancer : %s", err, command)
}

// RestartPendingStacks relance, au démarrage d'autosaver, les stacks qu'une sauvegarde
// interrompue a laissées arrêtées.
func RestartPendingStacks() {
	restartPending(orchestratorAction, Stats, nil)
}

// restartPending relance les stacks restées dans PendingStarts. warn peut être nil (hors sauvegarde).
func restartPending(stack stackAction, rec *stats.Store, warn func(string)) {
	for _, target := range rec.PendingStarts() {
		logger.Infof("Restarting %s, left stopped by a previous backup", target.Label())
		startStack(target, stack, rec, warn)
	}
}
