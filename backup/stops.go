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

// stoppedCopy est ce que RESTORE.md dit d'un dossier copié stack arrêtée.
type stoppedCopy struct {
	Stop    config.StopConfig
	Tree    tree
	HotCopy string // erreur de l'arrêt : le dossier a été copié pendant que l'appli tournait
}

// copyStopped copie stop.Path stack arrêtée. La stack est relancée même si l'arrêt ou la copie
// échouent : l'arrêt a pu réussir en partie.
func (j *job) copyStopped(a *archive, stop config.StopConfig) (stoppedCopy, error) {
	result := stoppedCopy{Stop: stop}

	j.rec.AddPendingStart(stop)
	logger.Infof("Stopping %s to copy %s", stop.Label(), stop.Path)
	if err := j.stack(stop, "stop"); err != nil {
		result.HotCopy = err.Error()
		j.warn(fmt.Sprintf("%s : arrêt impossible, copie à chaud : %s", stop.Label(), err))
	}

	var err error
	result.Tree, err = a.addTree(j.cfg.BackupSrc, stop.Path, j.excluded)

	startStack(stop, j.stack, j.rec, j.warn)
	return result, err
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
