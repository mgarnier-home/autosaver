package backup

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"mgarnier11.fr/go/autosaver/config"
	"mgarnier11.fr/go/autosaver/restic"
	"mgarnier11.fr/go/autosaver/stats"
)

// fake remplace orchestrator-cli et restic : il note les appels dans l'ordre et échoue sur demande.
type fake struct {
	events  []string
	fail    map[string]error // clé : l'événement, ex. "immich stop" ou "backup /backups/s3"
	alerts  []string         // notifications ntfy envoyées
	backups []fakeBackup
	docs    map[string]string // fichiers enregistrés par BackupFile
	n       int
}

type fakeBackup struct{ paths, excludes, tags []string }

func (f *fake) event(e string) error {
	f.events = append(f.events, e)
	return f.fail[e]
}

func (f *fake) action(target config.StopConfig, action string) error {
	return f.event(target.Stack + " " + action)
}

func (f *fake) Prepare() error { return f.event("prepare") }

func (f *fake) Backup(paths, excludes, tags []string, progress func(restic.Status)) (restic.Summary, error) {
	f.backups = append(f.backups, fakeBackup{paths, excludes, tags})
	err := f.event("backup " + strings.Join(paths, " "))
	if err != nil && !errors.Is(err, restic.ErrIncomplete) {
		return restic.Summary{}, err
	}
	progress(restic.Status{PercentDone: 100, BytesDone: 100, TotalBytes: 100})
	f.n++
	return restic.Summary{SnapshotID: fmt.Sprintf("%08d%s", f.n, strings.Repeat("f", 56)), TotalFilesProcessed: 2, TotalBytesProcessed: 100, DataAddedPacked: 10}, err
}

func (f *fake) BackupFile(name string, content []byte, tags []string) (restic.Summary, error) {
	if f.docs == nil {
		f.docs = map[string]string{}
	}
	f.docs[name] = string(content)
	return restic.Summary{SnapshotID: "doc"}, f.event("file " + name + " " + strings.Join(tags, ","))
}

func (f *fake) Forget(daily, monthly int) (int, error) {
	return 2, f.event(fmt.Sprintf("forget %d %d", daily, monthly))
}
func (f *fake) Prune() error              { return f.event("prune") }
func (f *fake) Check(subset string) error { return f.event("check " + subset) }

// monday et sunday sont des débuts de sauvegarde (heure de Paris : 02:30).
var (
	monday = time.Date(2026, 12, 21, 1, 30, 0, 0, time.UTC)
	sunday = time.Date(2026, 12, 27, 1, 30, 0, 0, time.UTC)
)

func runJob(t *testing.T, cfg *config.AppConfigFile, f *fake, startedAt time.Time) (*job, error) {
	t.Helper()
	delay, notify := startRetryDelay, sendNotification
	t.Cleanup(func() { startRetryDelay, sendNotification = delay, notify })
	startRetryDelay = 0
	sendNotification = func(title, message, _ string) error {
		f.alerts = append(f.alerts, title+"\n"+message)
		return nil
	}

	rec := stats.Open(filepath.Join(t.TempDir(), "stats.json"), time.Now)
	rec.Start()
	j := &job{cfg: cfg, stack: f.action, repo: f, rec: rec, sum: &summary{StartedAt: startedAt}}
	return j, j.run()
}

func testConfig() *config.AppConfigFile {
	return &config.AppConfigFile{
		BackupSrc:    "/backups",
		Host:         "atlas",
		Repository:   &config.RepositoryConfig{SSHHost: "box", SSHPort: 23, SSHUser: "u1", Path: "restic/atlas"},
		Retention:    config.RetentionConfig{Daily: 7, Monthly: 12},
		RestorePaths: map[string]string{"docker-data": "${ATLAS_DOCKER_DATA}", "s3": "/export/s3"},
		Exclude:      []string{"docker-data/ollama", "docker-data/paperless/export"},
		Stops: []config.StopConfig{
			{Paths: []string{"docker-data/immich/db"}, Host: "athena", Stack: "immich", Notes: "Originaux sur le RAID."},
			{Paths: []string{"docker-data/paperless"}, Host: "athena", Stack: "paperless", Service: "db"},
			{Paths: []string{"docker-data/seaweedfs", "s3"}, Host: "atlas", Stack: "storage"},
		},
	}
}

func TestJobBacksUpStoppedFoldersBetweenStopAndStart(t *testing.T) {
	f := &fake{}
	j, err := runJob(t, testConfig(), f, monday)
	if err != nil {
		t.Fatal(err)
	}

	want := []string{
		"prepare",
		"immich stop", "backup /backups/docker-data/immich/db", "immich start",
		"paperless stop", "backup /backups/docker-data/paperless", "paperless start",
		"storage stop", "backup /backups/docker-data/seaweedfs /backups/s3", "storage start",
		"backup /backups",
		"file RESTORE.md run-2026-12-21-0230,restore-doc",
		"forget 7 12",
	}
	if !slices.Equal(f.events, want) {
		t.Errorf("déroulement :\n%v\nattendu :\n%v", f.events, want)
	}

	rest := f.backups[len(f.backups)-1]
	for _, e := range []string{"/backups/docker-data/ollama", "/backups/docker-data/immich/db", "/backups/docker-data/paperless", "/backups/s3"} {
		if !slices.Contains(rest.excludes, e) {
			t.Errorf("le reste n'exclut pas %s : %v", e, rest.excludes)
		}
	}
	if !slices.Equal(rest.tags, []string{"run-2026-12-21-0230", "reste"}) || !slices.Equal(f.backups[0].tags, []string{"run-2026-12-21-0230", "stop"}) {
		t.Errorf("étiquettes : %v / %v", f.backups[0].tags, rest.tags)
	}
	if !slices.Contains(f.backups[1].excludes, "/backups/docker-data/paperless/export") {
		t.Errorf("exclusions de paperless : %v", f.backups[1].excludes)
	}

	if j.sum.Snapshots != 4 || j.sum.SentBytes != 40 || j.sum.SourceBytes != 400 || j.sum.Files != 8 {
		t.Errorf("résumé : %+v", j.sum)
	}
	if len(j.sum.Warnings) != 0 || len(j.rec.PendingStarts()) != 0 {
		t.Errorf("alertes %v, stacks à relancer %v", j.sum.Warnings, j.rec.PendingStarts())
	}

	// /stats garde un résumé par snapshot, dans l'ordre, avec la coupure des entrées de stops.
	j.rec.Finish(nil)
	snaps := j.rec.Snapshot().History[0].Snapshots
	var labels []string
	for _, s := range snaps {
		labels = append(labels, s.Label)
	}
	if want := []string{"immich (athena)", "paperless/db (athena)", "storage (atlas)", "reste"}; !slices.Equal(labels, want) {
		t.Errorf("snapshots de /stats : %v", labels)
	}
	if s := snaps[0]; !strings.HasPrefix(s.ID, "00000001") || s.SourceBytes != 100 || s.SentBytes != 10 || s.Files != 2 || s.HotCopy || s.Error != "" {
		t.Errorf("snapshot d'immich : %+v", s)
	}

	doc := f.docs["RESTORE.md"]
	for _, want := range []string{
		"# Restauration de atlas",
		"Sauvegarde du 21/12/2026 02:30 (heure de Paris)",
		"export RESTIC_REPOSITORY=sftp://u1@box:23/restic/atlas",
		"restic snapshots --tag run-2026-12-21-0230",
		`rev-list -1 --before="2026-12-21T01:30:00Z" main`,
		"### docker-data/immich/db — stack immich (athena)",
		"orchestrator-cli immich athena stop\n",
		"restic restore 00000001:/backups/docker-data/immich/db --target ${ATLAS_DOCKER_DATA}/immich/db --delete\n",
		"Originaux sur le RAID.",
		"### docker-data/paperless — service db de la stack paperless (athena)",
		"orchestrator-cli paperless athena stop --service db",
		"restic restore 00000002:/backups/docker-data/paperless --target ${ATLAS_DOCKER_DATA}/paperless --delete --exclude /export\n",
		"restic restore 00000003:/backups/s3 --target /export/s3 --delete\n",
		"restic restore 00000004:/backups/docker-data --target ${ATLAS_DOCKER_DATA}\n",
		"- `docker-data/ollama`",
	} {
		if !strings.Contains(doc, want) {
			t.Errorf("RESTORE.md sans %q :\n%s", want, doc)
		}
	}
	// s3 est entièrement dans stops : absent du reste, il n'est restauré qu'en section 2.
	if strings.Contains(doc, "00000004:/backups/s3") {
		t.Errorf("RESTORE.md restaure s3 depuis le reste, où il n'est pas :\n%s", doc)
	}
	if strings.Contains(doc, "⚠️") || strings.Contains(doc, "Alertes") {
		t.Errorf("RESTORE.md signale une alerte sans raison :\n%s", doc)
	}
}

func TestJobPrunesAndChecksOnSunday(t *testing.T) {
	f := &fake{}
	if _, err := runJob(t, testConfig(), f, sunday); err != nil {
		t.Fatal(err)
	}
	if got := f.events[len(f.events)-3:]; !slices.Equal(got, []string{"forget 7 12", "prune", "check 10/12"}) {
		t.Errorf("fin du dimanche : %v", got)
	}

	f = &fake{fail: map[string]error{"check 10/12": errors.New("pack abîmé")}}
	_, err := runJob(t, testConfig(), f, sunday)
	if se := (*stepError)(nil); !errors.As(err, &se) || se.step != "check" {
		t.Errorf("erreur : %v", err)
	}
	if len(f.alerts) != 1 || !strings.Contains(f.alerts[0], "Dépôt restic de atlas à vérifier") {
		t.Errorf("alertes : %v", f.alerts)
	}
}

// Chaque dimanche relit la fraction suivante, y compris au passage d'une année de 53 semaines ISO
// (2026) et aux changements d'heure.
func TestCheckSubsetAdvancesEverySunday(t *testing.T) {
	prev := checkSubset(sunday)
	for week := 1; week <= 60; week++ {
		got := checkSubset(sunday.AddDate(0, 0, 7*week))
		var p, g int
		fmt.Sscanf(prev, "%d/12", &p)
		fmt.Sscanf(got, "%d/12", &g)
		if g != p%12+1 {
			t.Fatalf("semaine %d : %s après %s", week, got, prev)
		}
		prev = got
	}
}

func TestJobUnreachableRepositoryStopsNothing(t *testing.T) {
	f := &fake{fail: map[string]error{"prepare": errors.New("connection refused")}}
	_, err := runJob(t, testConfig(), f, monday)
	if se := (*stepError)(nil); !errors.As(err, &se) || se.step != "prepare" {
		t.Errorf("erreur : %v", err)
	}
	if !slices.Equal(f.events, []string{"prepare"}) {
		t.Errorf("rien ne doit être arrêté si le dépôt est injoignable : %v", f.events)
	}
}

func TestJobStopFailureBacksUpHotAndStillStarts(t *testing.T) {
	f := &fake{fail: map[string]error{"immich stop": errors.New("no such host")}}
	j, err := runJob(t, testConfig(), f, monday)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(f.events, "immich start") {
		t.Errorf("immich doit être relancé même après un arrêt raté : %v", f.events)
	}
	if len(j.sum.Warnings) != 1 || !strings.Contains(j.sum.Warnings[0], "sauvegarde à chaud") {
		t.Errorf("alertes : %v", j.sum.Warnings)
	}
	j.rec.Finish(nil)
	if s := j.rec.Snapshot().History[0].Snapshots[0]; !s.HotCopy {
		t.Errorf("la sauvegarde à chaud doit se voir dans /stats : %+v", s)
	}
	if !strings.Contains(f.docs["RESTORE.md"], "⚠️ Sauvegarde à chaud : l'arrêt a échoué") {
		t.Errorf("RESTORE.md ne signale pas la sauvegarde à chaud :\n%s", f.docs["RESTORE.md"])
	}
}

func TestJobBackupFailureContinuesAndStillStarts(t *testing.T) {
	f := &fake{fail: map[string]error{"backup /backups/docker-data/immich/db": errors.New("broken pipe")}}
	j, err := runJob(t, testConfig(), f, monday)
	if err == nil || !strings.Contains(err.Error(), "immich (athena) : broken pipe") {
		t.Fatalf("erreur : %v", err)
	}
	if se := (*stepError)(nil); errors.As(err, &se) {
		t.Errorf("un snapshot raté n'est pas l'échec d'une étape : %v", se.step)
	}
	if !slices.Contains(f.events, "immich start") || !slices.Contains(f.events, "backup /backups") || !slices.Contains(f.events, "forget 7 12") {
		t.Errorf("la sauvegarde doit continuer : %v", f.events)
	}
	if len(j.rec.PendingStarts()) != 0 {
		t.Errorf("stack laissée à relancer : %v", j.rec.PendingStarts())
	}
	j.rec.Finish(err)
	if s := j.rec.Snapshot().History[0].Snapshots[0]; s.ID != "" || s.Error != "broken pipe" {
		t.Errorf("snapshot raté dans /stats : %+v", s)
	}
	doc := f.docs["RESTORE.md"]
	if !strings.Contains(doc, "⚠️ Snapshot raté cette nuit (broken pipe)") ||
		!strings.Contains(doc, "restic restore <snapshot>:/backups/docker-data/immich/db") {
		t.Errorf("RESTORE.md ne signale pas le snapshot raté :\n%s", doc)
	}
}

func TestJobStartFailureKeepsStackPendingAndAlerts(t *testing.T) {
	f := &fake{fail: map[string]error{"immich start": errors.New("timeout")}}
	j, err := runJob(t, testConfig(), f, monday)
	if err != nil {
		t.Fatal(err)
	}
	starts := 0
	for _, e := range f.events {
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
	if len(f.alerts) != 1 || !strings.Contains(f.alerts[0], "orchestrator-cli immich athena start") {
		t.Errorf("alertes ntfy : %v", f.alerts)
	}
	if len(j.sum.Warnings) != 1 || !strings.Contains(j.sum.Warnings[0], "relance impossible") {
		t.Errorf("alertes : %v", j.sum.Warnings)
	}

	// La sauvegarde suivante (ou le démarrage) relance la stack restée arrêtée.
	f.fail = nil
	restartPending(f.action, j.rec, nil)
	if len(j.rec.PendingStarts()) != 0 {
		t.Errorf("stack toujours à relancer : %v", j.rec.PendingStarts())
	}
}

func TestJobIncompleteSnapshotIsAWarning(t *testing.T) {
	f := &fake{fail: map[string]error{"backup /backups": fmt.Errorf("%w: permission denied", restic.ErrIncomplete)}}
	j, err := runJob(t, testConfig(), f, monday)
	if err != nil {
		t.Fatal(err)
	}
	if len(j.sum.Warnings) != 1 || !strings.Contains(j.sum.Warnings[0], "reste : fichiers illisibles") {
		t.Errorf("alertes : %v", j.sum.Warnings)
	}
	if !strings.Contains(f.docs["RESTORE.md"], "restic restore 00000004:/backups/docker-data") {
		t.Errorf("le snapshot incomplet doit être cité :\n%s", f.docs["RESTORE.md"])
	}
}
