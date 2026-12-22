package backup

import (
	"errors"
	"fmt"
	"strings"
	"time"
	_ "time/tzdata" // l'image peut ne pas avoir de base de fuseaux
)

var parisLocation, _ = time.LoadLocation("Europe/Paris")

var stepNames = map[string]string{
	"prepare":    "accès au dépôt",
	"restoreDoc": "RESTORE.md",
	"forget":     "rétention",
	"prune":      "nettoyage du dépôt",
	"check":      "vérification du dépôt",
}

// notification construit le message ntfy d'une sauvegarde ; la date vient en dernier, pas dans le titre.
func notification(host string, sum *summary, err error) (title, message, tags string) {
	date := sum.StartedAt.In(parisLocation).Format("02/01/2006 15:04")
	lines := []string{
		"Envoyé : " + formatBytes(sum.SentBytes) + " (lu " + formatBytes(sum.SourceBytes) + ")",
		"Durée : " + sum.Duration.Round(time.Second).String(),
	}
	if err == nil {
		lines = append(lines, fmt.Sprintf("Fichiers : %d, snapshots : %d", sum.Files, sum.Snapshots))
		title, tags = "Sauvegarde "+host+" réussie", "white_check_mark"
		if len(sum.Warnings) > 0 {
			title, tags = title+" avec alertes", "warning"
		}
	} else {
		lines = append([]string{"Raison : " + err.Error()}, lines...)
		if se := (*stepError)(nil); errors.As(err, &se) {
			lines = append(lines, "Étape : "+stepNames[se.step])
		}
		title, tags = "Sauvegarde "+host+" échouée", "x"
	}
	for _, w := range sum.Warnings {
		lines = append(lines, "⚠️ "+w)
	}
	return title, strings.Join(append(lines, date), "\n"), tags
}

func formatBytes(n int64) string {
	units := []string{"o", "Ko", "Mo", "Go", "To"}
	value, unit := float64(n), 0
	for value >= 1024 && unit < len(units)-1 {
		value /= 1024
		unit++
	}
	if unit == 0 {
		return fmt.Sprintf("%d o", n)
	}
	return strings.Replace(fmt.Sprintf("%.1f %s", value, units[unit]), ".", ",", 1)
}
