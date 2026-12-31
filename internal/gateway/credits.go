package gateway

import (
	"encoding/json"
	"errors"
	"io"
	"maps"
	"math"
	"net/http"
	"os"
	"sync"

	"qoderhub/internal/privatefile"
)

// Only aggregate credit spend and caps are durable. Credentials, prompts,
// account identifiers and individual inference records never enter this file.
type creditAccount struct {
	Limit     *float64 `json:"limit"`
	Spent     float64  `json:"spent"`
	Unsettled bool     `json:"unsettled,omitempty"`
}

type creditBook struct {
	mu       sync.Mutex
	path     string
	accounts map[string]creditAccount
	active   map[string]int
	invalid  bool
	dirty    bool
}

func validCreditLimit(n *float64) bool {
	return n == nil || (*n >= 0 && *n <= 1e9 && math.Round(*n*1e6)/1e6 == *n)
}

func openCreditBook(path string) *creditBook {
	b := &creditBook{path: path, accounts: make(map[string]creditAccount), active: make(map[string]int)}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return b
	}
	var stored map[string]creditAccount
	if err != nil || json.Unmarshal(data, &stored) != nil || stored == nil {
		b.invalid = true
		return b
	}
	for id, a := range stored {
		if !identifier.MatchString(id) || !validCreditLimit(a.Limit) || a.Spent < 0 {
			b.invalid = true
			return b
		}
	}
	b.accounts = stored
	return b
}

func (b *creditBook) saveLocked() bool {
	data, err := json.Marshal(b.accounts)
	b.dirty = err != nil || privatefile.Save(b.path, append(data, '\n')) != nil
	return !b.dirty
}

func (b *creditBook) snapshot() (map[string]creditAccount, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	snapshot := maps.Clone(b.accounts)
	for id := range b.active {
		row := snapshot[id]
		row.Unsettled = false // an active reservation is not a lost usage report
		snapshot[id] = row
	}
	return snapshot, b.invalid || b.dirty
}

// Reserve one inference at a time per capped key. Persist the reservation
// before dispatch so a crash cannot silently turn it into a free call.
func (b *creditBook) begin(id string) (int, string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.invalid || b.dirty && !b.saveLocked() {
		return 503, "API credit ledger unavailable"
	}
	a := b.accounts[id]
	if a.Limit != nil {
		if b.active[id] > 0 {
			return 429, "previous inference is settling for this API key"
		}
		if a.Unsettled {
			return 429, "missing credit usage for previous inference; administrator review required"
		}
		if a.Spent >= *a.Limit {
			return 429, "API key credit limit reached"
		}
		a.Unsettled = true
		b.accounts[id] = a
		if !b.saveLocked() {
			a.Unsettled = false
			b.accounts[id] = a
			return 503, "could not reserve API key credits"
		}
	}
	b.active[id]++
	return 0, ""
}

func (b *creditBook) finish(id string, row requestTrace) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.active[id]--
	if b.active[id] == 0 {
		delete(b.active, id)
	}
	a := b.accounts[id]
	if a.Limit == nil && row.Usage.Credits == nil {
		return true
	}
	if row.Usage.Credits != nil {
		a.Spent = math.Round((a.Spent+*row.Usage.Credits)*1e9) / 1e9
		a.Unsettled = false
	} else if row.Outcome == "gateway_error" || row.Outcome == "stream_error" || row.Status >= 400 && row.Status != 499 {
		a.Unsettled = false
	}
	// A successful but unpriced response, or an interrupted response,
	// remains unsettled until reviewed. Never equate missing credits to 0.
	b.accounts[id] = a
	return b.saveLocked()
}

func (b *creditBook) set(id string, limit *float64, reset bool) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.invalid {
		return errors.New("积分文件损坏或不可读，请检查后重启")
	}
	if b.active[id] != 0 {
		return errors.New("该密钥正在推理，请等待请求结束后重试")
	}
	previous, exists := b.accounts[id]
	next := previous
	next.Limit = limit
	if reset {
		next.Spent = 0
		next.Unsettled = false
	}
	b.accounts[id] = next
	if !b.saveLocked() {
		if exists {
			b.accounts[id] = previous
		} else {
			delete(b.accounts, id)
		}
		return errors.New("无法保存积分设置，请检查配置目录写入权限")
	}
	return nil
}

func (g *Gateway) updateCredits(w http.ResponseWriter, r *http.Request, cfg *Config) {
	var input struct {
		Limit json.RawMessage `json:"credit_limit"`
		Reset bool            `json:"reset"`
	}
	var limit *float64
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	dec.DisallowUnknownFields()
	if dec.Decode(&input) != nil || dec.Decode(new(any)) != io.EOF || json.Unmarshal(input.Limit, &limit) != nil || !validCreditLimit(limit) {
		jsonReply(w, 400, map[string]string{"error": "请填写 0 至 10 亿之间的积分，最多 6 位小数，留空表示不限"})
		return
	}
	g.reload.Lock()
	defer g.reload.Unlock()
	id := r.PathValue("id")
	if g.config.Load() != cfg {
		jsonReply(w, 409, map[string]string{"error": "配置已更新，请刷新后重试"})
		return
	}
	if _, ok := cfg.keys[id]; !ok {
		jsonReply(w, 404, map[string]string{"error": "该密钥不存在"})
		return
	}
	if err := g.credits.set(id, limit, input.Reset); err != nil {
		jsonReply(w, 409, map[string]string{"error": err.Error()})
		return
	}
	jsonReply(w, 200, map[string]bool{"ok": true})
}
