package gateway

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"qoderhub/internal/privatefile"
)

const maxManagedKeys = 256

type keyInfo struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Template  string    `json:"template"`
	Suffix    string    `json:"suffix"`
	CreatedAt time.Time `json:"created_at"`
}

type managedKey struct {
	keyInfo
	Digest string `json:"digest"`
}

func (c *Config) keyInfos() []keyInfo {
	rows := make([]keyInfo, len(c.managed))
	for i, k := range c.managed {
		rows[i] = k.keyInfo
	}
	return rows
}

// Use the template only for access rules. Request logs and Qoder sessions
// remain scoped to the unique ID of the issued key.
func (c *Config) policyKey(id string) string {
	for _, k := range c.managed {
		if k.ID == id {
			if k.Template == "" {
				if c.legacyPolicy {
					return "personal"
				}
				return id
			}
			return k.Template
		}
	}
	return id
}

func (c *Config) keyFile() string { return c.path + ".keys.local.json" }

func (c *Config) readManaged() ([]managedKey, error) {
	file, err := os.Open(c.keyFile())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var keys []managedKey
	reader := &io.LimitedReader{R: file, N: 1 << 20}
	dec := json.NewDecoder(reader)
	dec.DisallowUnknownFields()
	if dec.Decode(&keys) != nil || keys == nil || len(keys) > maxManagedKeys ||
		dec.Decode(new(any)) != io.EOF || reader.N == 0 {
		return nil, errors.New("invalid managed API key file")
	}
	return keys, nil
}

func validKeyName(name string) bool {
	return name != "" && name == strings.TrimSpace(name) && utf8.RuneCountInString(name) <= 48 &&
		strings.IndexFunc(name, func(r rune) bool { return !unicode.IsPrint(r) }) == -1
}

func (c *Config) validTemplate(id string) bool {
	if (id == "" || id == "personal") && (c.legacyPolicy || len(c.data.Keys) == 0) {
		return true
	}
	return slices.ContainsFunc(c.data.Keys, func(k keyConfig) bool { return k.ID == id })
}

func (c *Config) loadManaged() error {
	keys, err := c.readManaged()
	if err != nil {
		return err
	}
	used := map[[sha256.Size]byte]bool{c.adminKey: true}
	for _, sum := range c.keys {
		used[sum] = true
	}
	for _, upstream := range c.backends {
		used[sha256.Sum256([]byte(upstream.secret))] = true
	}
	for _, k := range keys {
		raw, err := hex.DecodeString(k.Digest)
		_, duplicate := c.keys[k.ID]
		if err != nil || len(raw) != sha256.Size || !identifier.MatchString(k.ID) || duplicate ||
			!validKeyName(k.Name) || len(k.Suffix) != 4 || k.CreatedAt.IsZero() || used[[sha256.Size]byte(raw)] {
			return errors.New("invalid or duplicate managed API key")
		}
		if !c.validTemplate(k.Template) {
			return errors.New("managed API key references a missing route template")
		}
		sum := [sha256.Size]byte(raw)
		c.keys[k.ID], used[sum] = sum, true
	}
	c.managed = keys
	return nil
}

// The reload lock serializes changes. Publish a new immutable snapshot only
// after the file has been replaced, without reopening the account provider.
func (g *Gateway) saveKeys(w http.ResponseWriter, current, next *Config) bool {
	disk, err := current.readManaged()
	if err != nil || !slices.Equal(disk, current.managed) {
		jsonReply(w, http.StatusConflict, map[string]string{"error": "密钥文件已更改或无法读取，请检查后重读配置"})
		return false
	}
	raw, err := json.MarshalIndent(next.managed, "", "  ")
	if err != nil || privatefile.Save(next.keyFile(), append(raw, '\n')) != nil {
		jsonReply(w, http.StatusInternalServerError, map[string]string{"error": "无法保存密钥，请检查配置目录写入权限"})
		return false
	}
	g.config.Store(next)
	return true
}

func (g *Gateway) createKey(w http.ResponseWriter, r *http.Request, requested *Config) {
	var input struct {
		Name     string   `json:"name"`
		Template string   `json:"template"`
		Limit    *float64 `json:"credit_limit"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	dec.DisallowUnknownFields()
	if dec.Decode(&input) != nil || dec.Decode(new(any)) != io.EOF || !validKeyName(input.Name) ||
		!requested.validTemplate(input.Template) {
		jsonReply(w, http.StatusBadRequest, map[string]string{"error": "请填写 1–48 个可见字符并选择有效的权限模板"})
		return
	}
	if !validCreditLimit(input.Limit) {
		jsonReply(w, 400, map[string]string{"error": "请填写 0 至 10 亿之间的积分，最多 6 位小数，留空表示不限"})
		return
	}
	g.reload.Lock()
	defer g.reload.Unlock()
	current := g.config.Load()
	if current != requested {
		jsonReply(w, http.StatusConflict, map[string]string{"error": "配置已更新，请刷新后重试"})
		return
	}
	if len(current.managed) >= maxManagedKeys {
		jsonReply(w, http.StatusConflict, map[string]string{"error": "已达到 256 个托管密钥的上限"})
		return
	}
	for _, k := range current.data.Keys {
		if strings.EqualFold(k.ID, input.Name) {
			jsonReply(w, http.StatusConflict, map[string]string{"error": "名称与配置密钥重复"})
			return
		}
	}
	for _, k := range current.managed {
		if strings.EqualFold(k.Name, input.Name) {
			jsonReply(w, http.StatusConflict, map[string]string{"error": "该密钥名称已存在"})
			return
		}
	}
	var raw [40]byte
	if _, err := rand.Read(raw[:]); err != nil {
		jsonReply(w, http.StatusInternalServerError, map[string]string{"error": "无法生成密钥"})
		return
	}
	secret := "sk-hub-" + hex.EncodeToString(raw[8:])
	sum := sha256.Sum256([]byte(secret))
	info := keyInfo{ID: "key-" + hex.EncodeToString(raw[:8]), Name: input.Name, Template: input.Template,
		CreatedAt: time.Now().UTC(), Suffix: secret[len(secret)-4:]}
	if _, found := current.keys[info.ID]; found {
		jsonReply(w, http.StatusConflict, map[string]string{"error": "密钥 ID 冲突，请重试"})
		return
	}
	next := *current
	next.managed = append(slices.Clone(current.managed), managedKey{info, hex.EncodeToString(sum[:])})
	next.keys = maps.Clone(current.keys)
	next.keys[info.ID] = sum
	if input.Limit != nil {
		if err := g.credits.set(info.ID, input.Limit, false); err != nil {
			jsonReply(w, http.StatusConflict, map[string]string{"error": err.Error()})
			return
		}
	}
	if g.saveKeys(w, current, &next) {
		jsonReply(w, http.StatusCreated, map[string]any{"key": info, "secret": secret})
	}
}

func (g *Gateway) revokeKey(w http.ResponseWriter, r *http.Request, current *Config) {
	g.reload.Lock()
	defer g.reload.Unlock()
	if g.config.Load() != current {
		jsonReply(w, http.StatusConflict, map[string]string{"error": "配置已更新，请刷新后重试"})
		return
	}
	id := r.PathValue("id")
	index := slices.IndexFunc(current.managed, func(k managedKey) bool { return k.ID == id })
	if index < 0 {
		jsonReply(w, http.StatusNotFound, map[string]string{"error": "未找到该托管密钥"})
		return
	}
	next := *current
	next.managed = slices.Delete(slices.Clone(current.managed), index, index+1)
	next.keys = maps.Clone(current.keys)
	delete(next.keys, id)
	if g.saveKeys(w, current, &next) {
		jsonReply(w, http.StatusOK, map[string]bool{"ok": true})
	}
}
