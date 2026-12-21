package backup

import (
	"archive/zip"
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ProtonMail/gopenpgp/v3/crypto"
	"mgarnier11.fr/go/autosaver/config"
	"mgarnier11.fr/go/autosaver/stats"
)

// fakeStacks remplace orchestrator-cli : il note les appels et échoue sur demande.
type fakeStacks struct {
	events []string
	fail   map[string]error // clé : "<stack> <action>"
	alerts []string         // notifications ntfy envoyées
}

func (f *fakeStacks) action(target config.StopConfig, action string) error {
	f.events = append(f.events, target.Stack+" "+action)
	return f.fail[target.Stack+" "+action]
}

// copied note le début d'une copie dans events ; plusieurs lectures d'affilée comptent pour une.
func (f *fakeStacks) copied(int64) {
	if len(f.events) == 0 || f.events[len(f.events)-1] != "copy" {
		f.events = append(f.events, "copy")
	}
}

func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// runJob fait tourner fill comme une sauvegarde, puis rend le zip déchiffré : nom -> contenu,
// et les noms de fichiers dans l'ordre de l'archive. Les notifications ntfy vont dans stacks.alerts.
func runJob(t *testing.T, cfg *config.AppConfigFile, stacks *fakeStacks) (*job, map[string]string, []string, error) {
	t.Helper()
	delay, notify := startRetryDelay, sendNotification
	t.Cleanup(func() { startRetryDelay, sendNotification = delay, notify })
	startRetryDelay = 0
	sendNotification = func(title, message, _ string) error {
		stacks.alerts = append(stacks.alerts, title+"\n"+message)
		return nil
	}

	privateKey, err := crypto.PGP().KeyGeneration().AddUserId("test", "test@example.com").New().GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	publicKey, _ := privateKey.ToPublic()

	rec := stats.Open(filepath.Join(t.TempDir(), "stats.json"), time.Now)
	rec.Start()
	j := &job{cfg: cfg, stack: stacks.action, rec: rec, sum: &summary{StartedAt: time.Date(2026, 12, 21, 1, 0, 0, 0, time.UTC)}}

	var out bytes.Buffer
	_, fillErr := writeArchive(&out, publicKey, stacks.copied, j.fill)
	if fillErr != nil {
		return j, nil, nil, fillErr
	}

	dec, _ := crypto.PGP().Decryption().DecryptionKey(privateKey).New()
	decrypted, err := dec.Decrypt(out.Bytes(), crypto.Auto)
	if err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(bytes.NewReader(decrypted.Bytes()), int64(len(decrypted.Bytes())))
	if err != nil {
		t.Fatal(err)
	}
	got, order := map[string]string{}, []string{}
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		if _, dup := got[f.Name]; dup {
			t.Errorf("%s archivé deux fois", f.Name)
		}
		rc, _ := f.Open()
		content, _ := io.ReadAll(rc)
		rc.Close()
		got[f.Name] = string(content)
		order = append(order, f.Name)
	}
	return j, got, order, nil
}

func testConfig(t *testing.T) *config.AppConfigFile {
	src := t.TempDir()
	writeTree(t, src, map[string]string{
		"immich/db/pg_data":        "base immich",
		"immich/upload/photo.jpg":  "photo",
		"paperless/db/ibdata":      "base paperless",
		"paperless/export/old.zip": "ancien export",
		"ollama/model.bin":         "modèle",
		"mealie.db":                "mealie",
	})
	return &config.AppConfigFile{
		FileName:    "backup-atlas.zip",
		BackupSrc:   src,
		RestorePath: "${ATLAS_DOCKER_DATA}",
		Exclude:     []string{"ollama", "paperless/export"},
		Stops: []config.StopConfig{
			{Path: "immich/db", Host: "athena", Stack: "immich", Notes: "Originaux sur le RAID."},
			{Path: "paperless", Host: "athena", Stack: "paperless", Service: "db"},
		},
	}
}

func TestJobCopiesStoppedFoldersBetweenStopAndStart(t *testing.T) {
	stacks := &fakeStacks{}
	j, got, order, err := runJob(t, testConfig(t), stacks)
	if err != nil {
		t.Fatal(err)
	}

	wantEvents := []string{"immich stop", "copy", "immich start", "paperless stop", "copy", "paperless start", "copy"}
	if !slices.Equal(stacks.events, wantEvents) {
		t.Errorf("déroulement %v, attendu %v", stacks.events, wantEvents)
	}
	for _, name := range []string{"immich/db/pg_data", "immich/upload/photo.jpg", "paperless/db/ibdata", "mealie.db", "RESTORE.md"} {
		if _, ok := got[name]; !ok {
			t.Errorf("%s absent de l'archive", name)
		}
	}
	for _, name := range []string{"ollama/model.bin", "paperless/export/old.zip"} {
		if _, ok := got[name]; ok {
			t.Errorf("%s est exclu mais archivé", name)
		}
	}
	if order[len(order)-1] != "RESTORE.md" {
		t.Errorf("RESTORE.md doit être le dernier fichier : %v", order)
	}
	if len(j.sum.Warnings) != 0 || len(j.rec.PendingStarts()) != 0 {
		t.Errorf("alertes %v, stacks à relancer %v", j.sum.Warnings, j.rec.PendingStarts())
	}

	doc := got["RESTORE.md"]
	for _, want := range []string{
		"# Restauration de backup-atlas",
		"Sauvegarde du 21/12/2026 02:00 (heure de Paris)",
		"soit `${ATLAS_DOCKER_DATA}` sur l'hôte",
		"gpg --output backup-atlas.zip --decrypt backup-atlas.zip.gpg",
		`rev-list -1 --before="2026-12-21T01:00:00Z" main`,
		"### immich/db — stack immich (athena)",
		"orchestrator-cli immich athena stop\n",
		"rsync -a --delete restore/immich/db/ ${ATLAS_DOCKER_DATA}/immich/db/",
		"sudo chown -R ",
		"Originaux sur le RAID.",
		"### paperless — service db de la stack paperless (athena)",
		"orchestrator-cli paperless athena stop --service db",
		"rsync -a --delete --exclude /export restore/paperless/ ${ATLAS_DOCKER_DATA}/paperless/",
		"- `ollama`",
	} {
		if !strings.Contains(doc, want) {
			t.Errorf("RESTORE.md sans %q :\n%s", want, doc)
		}
	}
	if strings.Contains(doc, "Copie à chaud") || strings.Contains(doc, "Alertes") {
		t.Errorf("RESTORE.md signale une alerte sans raison :\n%s", doc)
	}
}

func TestJobStopFailureCopiesHotAndStillStarts(t *testing.T) {
	stacks := &fakeStacks{fail: map[string]error{"immich stop": errors.New("no such host")}}
	j, got, _, err := runJob(t, testConfig(t), stacks)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(stacks.events, "immich start") {
		t.Errorf("immich doit être relancé même après un arrêt raté : %v", stacks.events)
	}
	if len(j.sum.Warnings) != 1 || !strings.Contains(j.sum.Warnings[0], "copie à chaud") {
		t.Errorf("alertes : %v", j.sum.Warnings)
	}
	if !strings.Contains(got["RESTORE.md"], "⚠️ Copie à chaud : l'arrêt a échoué") {
		t.Errorf("RESTORE.md ne signale pas la copie à chaud :\n%s", got["RESTORE.md"])
	}
}

func TestJobStartFailureKeepsStackPendingAndAlerts(t *testing.T) {
	stacks := &fakeStacks{fail: map[string]error{"immich start": errors.New("timeout")}}
	j, _, _, err := runJob(t, testConfig(t), stacks)
	if err != nil {
		t.Fatal(err)
	}
	starts := 0
	for _, e := range stacks.events {
		if e == "immich start" {
			starts++
		}
	}
	if starts != startAttempts {
		t.Errorf("%d essais de relance, %d attendus", starts, startAttempts)
	}
	if pending := j.rec.PendingStarts(); len(pending) != 1 || pending[0].Stack != "immich" {
		t.Errorf("stacks à relancer : %v", pending)
	}
	if len(stacks.alerts) != 1 || !strings.Contains(stacks.alerts[0], "orchestrator-cli immich athena start") {
		t.Errorf("alertes ntfy : %v", stacks.alerts)
	}
	if len(j.sum.Warnings) != 1 || !strings.Contains(j.sum.Warnings[0], "relance impossible") {
		t.Errorf("alertes : %v", j.sum.Warnings)
	}

	// La sauvegarde suivante (ou le démarrage) relance la stack restée arrêtée.
	stacks.fail = nil
	restartPending(stacks.action, j.rec, nil)
	if len(j.rec.PendingStarts()) != 0 {
		t.Errorf("stack toujours à relancer : %v", j.rec.PendingStarts())
	}
}

func TestJobCopyFailureStillStarts(t *testing.T) {
	cfg := testConfig(t)
	cfg.Stops[0].Path = "missing"
	stacks := &fakeStacks{}
	j, _, _, err := runJob(t, cfg, stacks)
	if err == nil {
		t.Fatal("un dossier de stops absent doit faire échouer la sauvegarde")
	}
	if !slices.Equal(stacks.events, []string{"immich stop", "immich start"}) {
		t.Errorf("déroulement : %v", stacks.events)
	}
	if len(j.rec.PendingStarts()) != 0 {
		t.Errorf("stack laissée à relancer : %v", j.rec.PendingStarts())
	}
}
