package config

import (
	"strings"
	"testing"

	"github.com/ProtonMail/gopenpgp/v3/crypto"
)

func TestParsePublicKey(t *testing.T) {
	privateKey, err := crypto.PGP().KeyGeneration().AddUserId("test", "test@example.com").New().GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	publicArmored, err := privateKey.GetArmoredPublicKey()
	if err != nil {
		t.Fatal(err)
	}
	privateArmored, err := privateKey.Armor()
	if err != nil {
		t.Fatal(err)
	}

	if _, err := parsePublicKey(publicArmored); err != nil {
		t.Errorf("clé publique refusée : %v", err)
	}
	// Forme d'une valeur d'env sur une seule ligne.
	if _, err := parsePublicKey(strings.ReplaceAll(publicArmored, "\n", `\n`)); err != nil {
		t.Errorf("clé publique avec \\n littéraux refusée : %v", err)
	}
	if _, err := parsePublicKey(privateArmored); err == nil {
		t.Error("une clé privée doit être refusée")
	}
	if _, err := parsePublicKey(""); err == nil {
		t.Error("une clé absente doit être refusée")
	}
}

func TestValidate(t *testing.T) {
	stop := func(path string) StopConfig { return StopConfig{Path: path, Host: "athena", Stack: "immich"} }
	cases := []struct {
		name    string
		cfg     AppConfigFile
		url     string
		wantErr bool
	}{
		{"config 1.3.0", AppConfigFile{}, "", false},
		{"stops et exclude valides", AppConfigFile{Exclude: []string{"ollama", "paperless/export"}, Stops: []StopConfig{stop("immich/db"), stop("paperless")}}, "http://zephyr", false},
		{"ORCHESTRATOR_URL manquant", AppConfigFile{Stops: []StopConfig{stop("immich/db")}}, "", true},
		{"chemin absolu", AppConfigFile{Exclude: []string{"/ollama"}}, "", true},
		{"chemin avec ..", AppConfigFile{Stops: []StopConfig{stop("../etc")}}, "http://zephyr", true},
		{"chemin non nettoyé", AppConfigFile{Stops: []StopConfig{stop("immich//db")}}, "http://zephyr", true},
		{"racine", AppConfigFile{Stops: []StopConfig{stop(".")}}, "http://zephyr", true},
		{"stops imbriqués", AppConfigFile{Stops: []StopConfig{stop("immich"), stop("immich/db")}}, "http://zephyr", true},
		{"stops exclu", AppConfigFile{Exclude: []string{"immich"}, Stops: []StopConfig{stop("immich/db")}}, "http://zephyr", true},
		{"hôte manquant", AppConfigFile{Stops: []StopConfig{{Path: "a", Stack: "immich"}}}, "http://zephyr", true},
		{"stack interdite", AppConfigFile{Stops: []StopConfig{{Path: "backup", Host: "atlas", Stack: "backup"}}}, "http://zephyr", true},
		{"préfixe sans être un sous-dossier", AppConfigFile{Stops: []StopConfig{stop("immich"), stop("immich-old")}}, "http://zephyr", false},
	}
	for _, c := range cases {
		if err := validate(&c.cfg, c.url); (err != nil) != c.wantErr {
			t.Errorf("%s : erreur %v, erreur attendue %v", c.name, err, c.wantErr)
		}
	}
}
