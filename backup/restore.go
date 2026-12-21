package backup

import (
	"fmt"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/mgarnier-home/utils/buildinfo"
	"mgarnier11.fr/go/autosaver/config"
)

// restoreDoc écrit RESTORE.md : de quoi tout restaurer avec la seule clé privée. Aucune valeur
// d'environnement n'y entre : restorePath est recopié tel quel, variables comprises.
func restoreDoc(cfg *config.AppConfigFile, startedAt time.Time, a *archive, copies []stoppedCopy, warnings []string) []byte {
	var b strings.Builder
	p := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	name := strings.TrimSuffix(cfg.FileName, filepath.Ext(cfg.FileName))

	p("# Restauration de %s", name)
	p("")
	p("- Sauvegarde du %s (heure de Paris), autosaver %s.", startedAt.In(parisLocation).Format("02/01/2006 15:04"), buildinfo.Get().Version)
	p("- Source : `%s` dans le conteneur, soit `%s` sur l'hôte.", cfg.BackupSrc, cfg.RestorePath)
	p("- %d fichiers, %s avant compression.", a.files, formatBytes(a.readBytes))

	if len(warnings) > 0 {
		p("")
		p("## Alertes de cette sauvegarde")
		p("")
		for _, w := range warnings {
			p("- %s", w)
		}
	}

	p("")
	p("## 1. Déchiffrer et extraire")
	p("")
	p("```sh")
	p("gpg --import autosaver-private.asc   # une fois par machine")
	p("gpg --output %s --decrypt %s.gpg", cfg.FileName, cfg.FileName)
	p("unzip %s -d restore/", cfg.FileName)
	p("```")

	p("")
	p("## 2. Reprendre les compose de cette date")
	p("")
	p("Les dossiers de bases ne se relisent qu'avec la même version majeure de Postgres ou MariaDB que")
	p("celle de la sauvegarde :")
	p("")
	p("```sh")
	p(`git -C orchestrator checkout $(git -C orchestrator rev-list -1 --before="%s" main)`, startedAt.UTC().Format(time.RFC3339))
	p("```")

	if len(copies) > 0 {
		p("")
		p("## 3. Dossiers copiés stack arrêtée")
		p("")
		p("Pour chacun : arrêter la stack, remplacer le dossier, remettre le propriétaire, relancer.")
		for _, c := range copies {
			writeStoppedCopy(p, cfg, c)
		}
	}

	p("")
	p("## 4. Autres dossiers")
	p("")
	p("Copiés sans arrêt de stack. Pour en restaurer un, arrêter la stack qui l'utilise, remplacer le")
	p("dossier avec `rsync -a --delete` (en ajoutant `--exclude` pour les chemins non sauvegardés qu'il")
	p("contient), puis la relancer.")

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

func writeStoppedCopy(p func(string, ...any), cfg *config.AppConfigFile, c stoppedCopy) {
	s := c.Stop
	target := fmt.Sprintf("stack %s (%s)", s.Stack, s.Host)
	cli := fmt.Sprintf("orchestrator-cli %s %s", s.Stack, s.Host)
	service := ""
	if s.Service != "" {
		target = fmt.Sprintf("service %s de la stack %s (%s)", s.Service, s.Stack, s.Host)
		service = " --service " + s.Service
	}
	dest := path.Join(cfg.RestorePath, s.Path)

	// --delete effacerait à la restauration ce qui n'a pas été sauvegardé.
	rsync := "rsync -a --delete"
	for _, e := range cfg.Exclude {
		if rel, ok := strings.CutPrefix(e, s.Path+"/"); ok {
			rsync += " --exclude /" + rel
		}
	}

	p("")
	p("### %s — %s", s.Path, target)
	p("")
	if c.HotCopy != "" {
		p("⚠️ Copie à chaud : l'arrêt a échoué (%s). Les bases de ce dossier peuvent être", c.HotCopy)
		p("incohérentes.")
		p("")
	}
	p("```sh")
	p("%s stop%s", cli, service)
	p("%s restore/%s/ %s/", rsync, s.Path, dest)
	if c.Tree.ownerIsKnown {
		p("sudo chown -R %d:%d %s", c.Tree.UID, c.Tree.GID, dest)
	}
	p("%s start%s", cli, service)
	p("```")
	if c.Tree.OtherOwners > 0 {
		p("")
		p("%d fichiers ou dossiers ont un autre propriétaire que %d:%d, à vérifier après le `chown`.", c.Tree.OtherOwners, c.Tree.UID, c.Tree.GID)
	}
	if s.Notes != "" {
		p("")
		p("%s", s.Notes)
	}
}
