package gateway

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"qoderhub/internal/qoder"
)

func InitConfig(filename string) error {
	filename, err := filepath.Abs(filename)
	if err != nil {
		return err
	}
	if _, err := os.Lstat(filename); !errors.Is(err, os.ErrNotExist) {
		if err == nil {
			return errors.New("gateway config already exists")
		}
		return err
	}
	const secretName = "hub-secrets.json"
	settings := fileConfig{
		Listen: "127.0.0.1:8790", AdminPath: "/dashboard", SecretsFile: secretName,
		AdminKeyEnv: "HUB_ADMIN_KEY", MaxInflight: 8, MaxBodyMiB: 16, Timeout: "15m",
		Keys:      []keyConfig{{ID: "personal", SecretEnv: "HUB_PERSONAL_KEY"}},
		Upstreams: []upstreamConfig{{ID: "qoder", Type: "qoder"}},
		Routes:    []routeConfig{{ID: "qoder-default", Model: "*", Keys: []string{"personal"}, Upstreams: []string{"qoder"}}},
		Qoder:     qoder.Settings{AccountsDir: "accounts", DefaultRealm: "cn"},
	}
	keys := make(map[string]string)
	for _, name := range []string{settings.AdminKeyEnv, settings.Keys[0].SecretEnv} {
		var value [32]byte
		if _, err := rand.Read(value[:]); err != nil {
			return err
		}
		keys[name] = hex.EncodeToString(value[:])
	}
	dir := filepath.Dir(filename)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	secrets := filepath.Join(dir, secretName)
	if err := createJSON(secrets, keys); err != nil {
		return err
	}
	if err := createJSON(filename, settings); err != nil {
		_ = os.Remove(secrets)
		return err
	}
	return nil
}

func createJSON(filename string, data any) error {
	file, err := os.OpenFile(filename, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	encoder := json.NewEncoder(file)
	encoder.SetIndent("", "  ")
	err = errors.Join(encoder.Encode(data), file.Close())
	if err != nil {
		_ = os.Remove(filename)
	}
	return err
}
