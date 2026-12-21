package backup

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestNotification(t *testing.T) {
	sum := &summary{
		StartedAt:    time.Date(2026, 12, 19, 1, 0, 0, 0, time.UTC),
		Duration:     72*time.Minute + 400*time.Millisecond,
		SourceBytes:  20 << 30,
		ArchiveBytes: 18<<30 + 400<<20,
		Files:        1234,
	}

	title, message, _ := notification("backup-atlas.zip", sum, nil)
	if title != "Sauvegarde backup-atlas réussie" {
		t.Errorf("titre : %q", title)
	}
	want := "Taille : 18,4 Go (source 20,0 Go)\nDurée : 1h12m0s\nFichiers : 1234\n19/12/2026 02:00"
	if message != want {
		t.Errorf("message :\n%s\nattendu :\n%s", message, want)
	}

	sum.Step, sum.Percent = "upload", 43.7
	title, message, _ = notification("backup-atlas.zip", sum, errors.New("connection lost"))
	if title != "Sauvegarde backup-atlas échouée" {
		t.Errorf("titre : %q", title)
	}
	for _, part := range []string{"Raison : connection lost", "Échec à 43 % (envoi)", "Taille : 20,0 Go", "Durée : 1h12m0s"} {
		if !strings.Contains(message, part) {
			t.Errorf("message sans %q :\n%s", part, message)
		}
	}
	if !strings.HasSuffix(message, "\n19/12/2026 02:00") {
		t.Errorf("la date doit être la dernière ligne :\n%s", message)
	}

	sum.Warnings = []string{"immich (athena) : arrêt impossible, copie à chaud : timeout"}
	title, message, tags := notification("backup-atlas.zip", &summary{StartedAt: sum.StartedAt, Warnings: sum.Warnings}, nil)
	if title != "Sauvegarde backup-atlas réussie avec alertes" || tags != "warning" ||
		!strings.HasSuffix(message, "\n⚠️ immich (athena) : arrêt impossible, copie à chaud : timeout\n19/12/2026 02:00") {
		t.Errorf("succès avec alertes : %q %q\n%s", title, tags, message)
	}

	sum.Step, sum.Warnings = "", nil
	if _, message, _ = notification("backup-atlas.zip", sum, errors.New("ssh")); !strings.Contains(message, "Échec avant le début de l'envoi") {
		t.Errorf("échec avant l'envoi mal décrit :\n%s", message)
	}
}

func TestFormatBytes(t *testing.T) {
	for n, want := range map[int64]string{0: "0 o", 1023: "1023 o", 1536: "1,5 Ko", 5 << 40: "5,0 To"} {
		if got := formatBytes(n); got != want {
			t.Errorf("formatBytes(%d) = %q, attendu %q", n, got, want)
		}
	}
}
