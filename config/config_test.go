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
