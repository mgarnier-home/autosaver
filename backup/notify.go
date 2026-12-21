package backup

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"
	_ "time/tzdata" // l'image peut ne pas avoir de base de fuseaux
)

var parisLocation, _ = time.LoadLocation("Europe/Paris")

var stepNames = map[string]string{"upload": "envoi", "cleanup": "nettoyage"}

// notification construit le message ntfy d'une sauvegarde ; la date vient en dernier, pas dans le titre.
func notification(fileName string, sum *summary, err error) (title, message, tags string) {
	name := strings.TrimSuffix(fileName, filepath.Ext(fileName))
	duration := sum.Duration.Round(time.Second).String()
	date := sum.StartedAt.In(parisLocation).Format("02/01/2006 15:04")
	var warnings []string
	for _, w := range sum.Warnings {
		warnings = append(warnings, "⚠️ "+w)
	}

	if err == nil {
		lines := []string{
			"Taille : " + formatBytes(sum.ArchiveBytes) + " (source " + formatBytes(sum.SourceBytes) + ")",
			"Durée : " + duration,
			fmt.Sprintf("Fichiers : %d", sum.Files),
		}
		lines = append(append(lines, warnings...), date)
		if len(warnings) > 0 {
			return "Sauvegarde " + name + " réussie avec alertes", strings.Join(lines, "\n"), "warning"
		}
		return "Sauvegarde " + name + " réussie", strings.Join(lines, "\n"), "white_check_mark"
	}

	failedAt := "Échec avant le début de l'envoi"
	if step, ok := stepNames[sum.Step]; ok {
		failedAt = fmt.Sprintf("Échec à %d %% (%s)", int(sum.Percent), step)
	}
	lines := []string{
		"Raison : " + err.Error(),
		failedAt,
		"Taille : " + formatBytes(sum.SourceBytes),
		"Durée : " + duration,
	}
	lines = append(append(lines, warnings...), date)
	return "Sauvegarde " + name + " échouée", strings.Join(lines, "\n"), "x"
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
