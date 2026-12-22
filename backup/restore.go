package backup

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/mgarnier-home/utils/buildinfo"
	"mgarnier11.fr/go/autosaver/config"
)

// restoreDoc écrit RESTORE.md : pour chaque snapshot de la nuit, la commande qui le restaure.
// Aucune valeur d'environnement n'y entre : restorePaths est recopié tel quel, variables comprises.
func restoreDoc(cfg *config.AppConfigFile, startedAt time.Time, tag string, stopped []stoppedSnapshot, rest snapshotResult, warnings []string) []byte {
	var b strings.Builder
	p := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }

	p("# Restauration de %s", cfg.Host)
	p("")
	p("- Sauvegarde du %s (heure de Paris), autosaver %s.", startedAt.In(parisLocation).Format("02/01/2006 15:04"), buildinfo.Get().Version)
	p("- Snapshots de cette nuit : étiquette `%s`, hôte `%s`.", tag, cfg.Host)

	if len(warnings) > 0 {
		p("")
		p("## Alertes de cette sauvegarde")
		p("")
		for _, w := range warnings {
			p("- %s", w)
		}
	}

	p("")
	p("## 0. Accès au dépôt")
	p("")
	p("Avec restic 0.17 ou plus récent, en root pour que les propriétaires des fichiers soient restaurés :")
	p("")
	p("```sh")
	p("export RESTIC_REPOSITORY=%s", cfg.Repository.URL())
	p("export RESTIC_PASSWORD=…   # conservé hors du homelab")
	p("restic snapshots --tag %s", tag)
	p("```")
	p("")
	p("Ce fichier se relit avec `restic dump latest --tag restore-doc /RESTORE.md`.")

	p("")
	p("## 1. Reprendre les compose de cette date")
	p("")
	p("Les dossiers de bases ne se relisent qu'avec la même version majeure de Postgres ou MariaDB que")
	p("celle de la sauvegarde :")
	p("")
	p("```sh")
	p(`git -C orchestrator checkout $(git -C orchestrator rev-list -1 --before="%s" main)`, startedAt.UTC().Format(time.RFC3339))
	p("```")

	if len(stopped) > 0 {
		p("")
		p("## 2. Dossiers sauvegardés stack arrêtée")
		p("")
		p("Pour chacun : arrêter la stack, restaurer, relancer. `--delete` retire ce qui n'est pas dans le")
		p("snapshot.")
		for _, s := range stopped {
			writeStopped(p, cfg, s)
		}
	}

	p("")
	p("## 3. Le reste")
	p("")
	p("Sauvegardé sans arrêt de stack. Pour un dossier précis, arrêter la stack qui l'utilise et ajouter")
	p("son chemin après `:` et `--target`. Pas de `--delete` ici : les dossiers de la section 2 ne sont")
	p("pas dans ce snapshot et seraient effacés.")
	p("")
	writeFailure(p, rest, cfg.BackupSrc)
	p("```sh")
	tops := make([]string, 0, len(cfg.RestorePaths))
	for top := range cfg.RestorePaths {
		tops = append(tops, top)
	}
	slices.Sort(tops)
	for _, top := range tops {
		// Un dossier de premier niveau entièrement dans stops n'est pas dans ce snapshot.
		if slices.ContainsFunc(cfg.Stops, func(s config.StopConfig) bool { return slices.Contains(s.Paths, top) }) {
			continue
		}
		p("restic restore %s:%s --target %s", shortID(rest.ID), filepath.Join(cfg.BackupSrc, top), cfg.HostPath(top))
	}
	p("```")

	if len(cfg.Exclude) > 0 {
		p("")
		p("## Non sauvegardé")
		p("")
		for _, e := range cfg.Exclude {
			p("- `%s`", e)
		}
	}

	return []byte(b.String())
}

func writeStopped(p func(string, ...any), cfg *config.AppConfigFile, s stoppedSnapshot) {
	stop := s.Stop
	target := fmt.Sprintf("stack %s (%s)", stop.Stack, stop.Host)
	cli := fmt.Sprintf("orchestrator-cli %s %s", stop.Stack, stop.Host)
	service := ""
	if stop.Service != "" {
		target = fmt.Sprintf("service %s de la stack %s (%s)", stop.Service, stop.Stack, stop.Host)
		service = " --service " + stop.Service
	}

	p("")
	p("### %s — %s", strings.Join(stop.Paths, ", "), target)
	p("")
	if s.HotCopy != "" {
		p("⚠️ Sauvegarde à chaud : l'arrêt a échoué (%s). Les bases de ce dossier peuvent être", s.HotCopy)
		p("incohérentes.")
		p("")
	}
	writeFailure(p, s.snapshotResult, filepath.Join(cfg.BackupSrc, stop.Paths[0]))
	p("```sh")
	p("%s stop%s", cli, service)
	for _, path := range stop.Paths {
		cmd := fmt.Sprintf("restic restore %s:%s --target %s --delete", shortID(s.ID), filepath.Join(cfg.BackupSrc, path), cfg.HostPath(path))
		// --delete effacerait ce qui n'a pas été sauvegardé : les exclusions du dossier sont protégées.
		for _, e := range cfg.Exclude {
			if rel, ok := strings.CutPrefix(e, path+"/"); ok {
				cmd += " --exclude /" + rel
			}
		}
		p("%s", cmd)
	}
	p("%s start%s", cli, service)
	p("```")
	if stop.Notes != "" {
		p("")
		p("%s", stop.Notes)
	}
}

// writeFailure signale un snapshot raté cette nuit et dit où trouver le précédent.
func writeFailure(p func(string, ...any), s snapshotResult, path string) {
	if s.Err == nil {
		return
	}
	p("⚠️ Snapshot raté cette nuit (%v). Prendre le précédent, listé par", s.Err)
	p("`restic snapshots --path %s`, à la place de `<snapshot>`.", path)
	p("")
}

func shortID(id string) string {
	if id == "" {
		return "<snapshot>"
	}
	return id[:min(8, len(id))]
}
