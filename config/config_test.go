package config

import (
	"os"
	"path/filepath"
	"testing"
)

func validConfig() AppConfigFile {
	return AppConfigFile{
		BackupSrc:  "/backups",
		Host:       "atlas",
		Repository: &RepositoryConfig{SSHHost: "box", SSHPort: 23, SSHUser: "u1", Path: "restic/atlas"},
	}
}

func TestValidate(t *testing.T) {
	stop := func(paths ...string) StopConfig { return StopConfig{Paths: paths, Host: "athena", Stack: "immich"} }
	with := func(f func(c *AppConfigFile)) AppConfigFile {
		c := validConfig()
		f(&c)
		return c
	}
	cases := []struct {
		name    string
		cfg     AppConfigFile
		url     string
		wantErr bool
	}{
		{"minimale", validConfig(), "", false},
		{"stops et exclude valides", with(func(c *AppConfigFile) {
			c.Exclude = []string{"docker-data/ollama", "docker-data/paperless/export"}
			c.Stops = []StopConfig{stop("docker-data/immich/db"), stop("docker-data/paperless"), stop("docker-data/seaweedfs", "s3")}
		}), "http://zephyr", false},
		{"host manquant", with(func(c *AppConfigFile) { c.Host = "" }), "", true},
		{"backupSrc relatif", with(func(c *AppConfigFile) { c.BackupSrc = "backups" }), "", true},
		{"dépôt manquant", with(func(c *AppConfigFile) { c.Repository = nil }), "", true},
		{"rétention négative", with(func(c *AppConfigFile) { c.Retention.Daily = -1 }), "", true},
		{"ORCHESTRATOR_URL manquant", with(func(c *AppConfigFile) { c.Stops = []StopConfig{stop("a")} }), "", true},
		{"chemin absolu", with(func(c *AppConfigFile) { c.Exclude = []string{"/ollama"} }), "", true},
		{"chemin avec ..", with(func(c *AppConfigFile) { c.Stops = []StopConfig{stop("../etc")} }), "http://zephyr", true},
		{"chemin non nettoyé", with(func(c *AppConfigFile) { c.Stops = []StopConfig{stop("immich//db")} }), "http://zephyr", true},
		{"racine", with(func(c *AppConfigFile) { c.Stops = []StopConfig{stop(".")} }), "http://zephyr", true},
		{"sans chemin", with(func(c *AppConfigFile) { c.Stops = []StopConfig{stop()} }), "http://zephyr", true},
		{"stops imbriqués", with(func(c *AppConfigFile) { c.Stops = []StopConfig{stop("immich"), stop("immich/db")} }), "http://zephyr", true},
		{"imbriqués dans une même entrée", with(func(c *AppConfigFile) { c.Stops = []StopConfig{stop("s3", "s3/data")} }), "http://zephyr", true},
		{"stops exclu", with(func(c *AppConfigFile) {
			c.Exclude = []string{"immich"}
			c.Stops = []StopConfig{stop("immich/db")}
		}), "http://zephyr", true},
		{"hôte manquant", with(func(c *AppConfigFile) { c.Stops = []StopConfig{{Paths: []string{"a"}, Stack: "immich"}} }), "http://zephyr", true},
		{"stack interdite", with(func(c *AppConfigFile) {
			c.Stops = []StopConfig{{Paths: []string{"backup"}, Host: "atlas", Stack: "backup"}}
		}), "http://zephyr", true},
		{"préfixe sans être un sous-dossier", with(func(c *AppConfigFile) { c.Stops = []StopConfig{stop("immich"), stop("immich-old")} }), "http://zephyr", false},
	}
	for _, c := range cases {
		if err := validate(&c.cfg, c.url); (err != nil) != c.wantErr {
			t.Errorf("%s : erreur %v, erreur attendue %v", c.name, err, c.wantErr)
		}
	}

	c := validConfig()
	c.Repository.SSHPort = 0
	_ = validate(&c, "")
	if c.Retention != (RetentionConfig{Daily: 7, Monthly: 12}) || c.Repository.SSHPort != 22 {
		t.Errorf("valeurs par défaut : %+v, port %d", c.Retention, c.Repository.SSHPort)
	}
	if got := c.Repository.URL(); got != "sftp://u1@box:22/restic/atlas" {
		t.Errorf("URL : %s", got)
	}
}

func TestCheckSources(t *testing.T) {
	src := t.TempDir()
	for _, d := range []string{"docker-data/immich/db", "s3"} {
		if err := os.MkdirAll(filepath.Join(src, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	c := AppConfigFile{
		BackupSrc:    src,
		RestorePaths: map[string]string{"docker-data": "${ATLAS_DOCKER_DATA}", "s3": "/export/s3"},
		Stops:        []StopConfig{{Paths: []string{"docker-data/immich/db"}}},
	}
	if err := checkSources(&c); err != nil {
		t.Errorf("config valide refusée : %v", err)
	}
	if got := c.HostPath("docker-data/immich/db"); got != "${ATLAS_DOCKER_DATA}/immich/db" {
		t.Errorf("HostPath : %s", got)
	}
	if got := c.HostPath("s3"); got != "/export/s3" {
		t.Errorf("HostPath : %s", got)
	}

	delete(c.RestorePaths, "s3")
	if err := checkSources(&c); err == nil {
		t.Error("un dossier sans restorePaths doit être refusé")
	}
	c.RestorePaths["s3"] = "/export/s3"
	c.Stops[0].Paths = []string{"docker-data/missing"}
	if err := checkSources(&c); err == nil {
		t.Error("un dossier de stops absent doit être refusé")
	}
}
