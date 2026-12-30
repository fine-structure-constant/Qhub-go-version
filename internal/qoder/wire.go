package qoder

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/md5"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const chatEndpoint = "/algo/api/v2/service/pro/sse/agent_chat_generation?FetchKeys=llm_model_result&AgentId=agent_common&Encode=1"
const clientProtocol = "1.2.2-hotfix.2"

const gatewayPublicKey = `-----BEGIN PUBLIC KEY-----
MIGfMA0GCSqGSIb3DQEBAQUAA4GNADCBiQKBgQDA8iMH5c02LilrsERw9t6Pv5Nc
4k6Pz1EaDicBMpdpxKduSZu5OANqUq8er4GM95omAGIOPOh+Nx0spthYA2BqGz+l
6HRkPJ7S236FZz73In/KVuLnwI8JJ2CbuJap8kvheCCZpmAWpb/cPx/3Vr/J6I17
XcW+ML9FoCI6AOvOzwIDAQAB
-----END PUBLIC KEY-----`

var qoderEncoding = base64.NewEncoding("_doRTgHZBKcGVjlvpC,@aFSx#DPuNJme&i*MzLOEn)sUrthbf%Y^w.(kIQyXqWA!").WithPadding('$')

func encodeBody(raw []byte) string {
	encoded := qoderEncoding.EncodeToString(raw)
	size := len(encoded) / 3
	return encoded[len(encoded)-size:] + encoded[size:len(encoded)-size] + encoded[:size]
}

func compactJSON(value any) ([]byte, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buffer.Bytes(), []byte{'\n'}), nil
}

func authorizeInference(req *http.Request, a account, device, modelKey, body string, now time.Time) error {
	block, _ := pem.Decode([]byte(gatewayPublicKey))
	if block == nil {
		return errors.New("invalid configured Qoder public key")
	}
	decoded, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return err
	}
	identity, err := compactJSON(map[string]string{
		"name": a.Nickname, "aid": a.UID, "uid": a.UID, "yx_uid": "",
		"organization_id": a.OrgID, "organization_name": a.OrgName, "user_type": a.UserType,
		"security_oauth_token": a.AccessToken, "refresh_token": a.RefreshToken,
	})
	if err != nil {
		return err
	}
	keyText, err := randomHex(8)
	if err != nil {
		return err
	}
	key := []byte(keyText)
	rsaKey, ok := decoded.(*rsa.PublicKey)
	if !ok {
		return errors.New("invalid Qoder RSA public key")
	}
	// This wire format uses the provider's public key and the user's existing
	// account credential. Both primitives are provided by Go's standard library.
	wrapped, err := rsa.EncryptPKCS1v15(rand.Reader, rsaKey, key)
	if err != nil {
		return err
	}
	cipherBlock, err := aes.NewCipher(key)
	if err != nil {
		return err
	}
	padding := aes.BlockSize - len(identity)%aes.BlockSize
	message := append(identity, bytes.Repeat([]byte{byte(padding)}, padding)...)
	cipher.NewCBCEncrypter(cipherBlock, key).CryptBlocks(message, message)
	requestID, err := randomUUID()
	if err != nil {
		return err
	}
	packet, err := compactJSON(map[string]string{
		"cosyVersion": clientProtocol, "ideVersion": "", "info": base64.StdEncoding.EncodeToString(message),
		"requestId": requestID, "version": "v1",
	})
	if err != nil {
		return err
	}
	payload := base64.StdEncoding.EncodeToString(packet)
	sessionKey := base64.StdEncoding.EncodeToString(wrapped)
	date := strconv.FormatInt(now.Unix(), 10)
	requestPath := strings.TrimPrefix(req.URL.Path, "/algo")
	signature := md5.New() // Required by Qoder's existing request format.
	for _, part := range []string{payload, "\n", sessionKey, "\n", date, "\n", body, "\n", requestPath} {
		_, _ = signature.Write([]byte(part))
	}

	headers := req.Header
	headers.Set("Authorization", "Bearer COSY."+payload+"."+hex.EncodeToString(signature.Sum(nil)))
	headers.Set("Cosy-Date", date)
	headers.Set("Cosy-Key", sessionKey)
	headers.Set("Cosy-User", a.UID)
	headers.Set("Cosy-Version", clientProtocol)
	headers.Set("Cosy-ClientType", "10")
	headers.Set("Cosy-Business-Product", "app")
	headers.Set("Cosy-Business-Type", "agent")
	headers.Set("Cosy-Scene", "app")
	headers.Set("Cosy-Data-Policy", "disagree")
	headers.Set("Cosy-MachineId", device)
	headers.Set("Cosy-MachineOS", runtime.GOOS)
	if hostname, err := os.Hostname(); err == nil {
		headers.Set("Cosy-MachineHostname", hostname)
	}
	headers.Set("Login-Version", "v2")
	headers.Set("Content-Type", "application/json")
	headers.Set("Accept", "text/event-stream")
	headers.Set("Accept-Encoding", "identity")
	headers.Set("X-Model-Key", modelKey)
	headers.Set("X-Model-Source", "system")
	headers.Set("User-Agent", "QoderHub-Go")
	return nil
}

func (p *Provider) postInference(ctx context.Context, a account, modelKey string, body []byte) (*http.Response, error) {
	if !usableToken(a, time.Now()) {
		return nil, &APIError{503, "Qoder account needs an active access token"}
	}
	origin, err := p.endpoints(a.Realm, a.VPC)
	if err != nil {
		return nil, err
	}
	device, err := p.store.installationID()
	if err != nil {
		return nil, err
	}
	encoded := encodeBody(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, origin.gateway+chatEndpoint, strings.NewReader(encoded))
	if err != nil {
		return nil, err
	}
	if err := authorizeInference(req, a, device, modelKey, encoded, time.Now()); err != nil {
		return nil, err
	}
	return p.client.Do(req)
}
