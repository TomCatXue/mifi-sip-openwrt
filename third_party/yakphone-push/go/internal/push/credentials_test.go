package push

import (
	"crypto/ecdsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestEmbeddedProductionCredential(t *testing.T) {
	file := groupedTestConfig(validConfig())
	file.Common.KeyFile = ""
	file.Common.KeyID = ""
	file.Common.TeamID = ""
	path := filepath.Join(t.TempDir(), "config.yml")
	data, err := yaml.Marshal(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	c, err := loadConfig(path)
	if err != nil || c.KeyFile != "" || c.KeyID != publicKeyID || c.TeamID != publicTeamID {
		t.Fatalf("embedded production configuration failed: %v", err)
	}
	jwt, err := providerJWT(c)
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(jwt, ".")
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(signature) != 64 {
		t.Fatal("wrong JWT signature")
	}
	block, _ := pem.Decode([]byte(publicAPNsPrivateKey))
	key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if !ecdsa.Verify(&key.(*ecdsa.PrivateKey).PublicKey, digest[:], new(big.Int).SetBytes(signature[:32]), new(big.Int).SetBytes(signature[32:])) {
		t.Fatal("embedded signing failed")
	}
	header, _ := base64.RawURLEncoding.DecodeString(parts[0])
	var h JWTHeader
	if err := json.Unmarshal(header, &h); err != nil || h.KeyID != publicKeyID {
		t.Fatal("wrong embedded key identifier")
	}
	c.Environment = "development"
	if _, err := providerJWT(c); err == nil {
		t.Fatal("production embedded key used for development")
	}
	file.Common.Environment = "development"
	data, _ = yaml.Marshal(file)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadConfig(path); err == nil || !strings.Contains(err.Error(), "production-only") {
		t.Fatal("development must use an explicit local key")
	}
}
