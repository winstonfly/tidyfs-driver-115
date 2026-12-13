package driver115

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	qrcode "github.com/skip2/go-qrcode"
)

const defaultUserAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0.0.0 Safari/537.36"

type Session struct {
	App       string `json:"app"`
	UserID    string `json:"user_id,omitempty"`
	UserName  string `json:"user_name,omitempty"`
	Cookie    string `json:"cookie"`
	CreatedAt string `json:"created_at"`
}

func DefaultSessionPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".tidyfs", "115-session.json"), nil
}

func LoadSession(sessionPath string) (*Session, error) {
	if sessionPath == "" {
		var err error
		sessionPath, err = DefaultSessionPath()
		if err != nil {
			return nil, err
		}
	}
	raw, err := os.ReadFile(sessionPath)
	if err != nil {
		return nil, err
	}
	var s Session
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, fmt.Errorf("parse session %s: %w", sessionPath, err)
	}
	if strings.TrimSpace(s.Cookie) == "" {
		return nil, fmt.Errorf("empty cookie in session %s", sessionPath)
	}
	return &s, nil
}

func SaveSession(sessionPath string, s *Session) error {
	if sessionPath == "" {
		var err error
		sessionPath, err = DefaultSessionPath()
		if err != nil {
			return err
		}
	}
	if err := os.MkdirAll(filepath.Dir(sessionPath), 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(sessionPath, raw, 0o600)
}

type qrTokenResp struct {
	State int `json:"state"`
	Data  struct {
		UID    string `json:"uid"`
		Time   int64  `json:"time"`
		Sign   string `json:"sign"`
		QRCode string `json:"qrcode"`
	} `json:"data"`
	Message string `json:"message"`
}

type qrStatusResp struct {
	State int `json:"state"`
	Data  struct {
		Status int    `json:"status"` // 0=waiting, 1=scanned, 2=confirmed, -1=expired, -2=cancelled
		Msg    string `json:"msg"`
	} `json:"data"`
}

type qrLoginResp struct {
	State   int    `json:"state"`
	Message string `json:"message"`
	Data    struct {
		UserID   json.RawMessage `json:"user_id"`
		UserName string          `json:"user_name"`
		Cookie   struct {
			UID  string `json:"UID"`
			CID  string `json:"CID"`
			SEID string `json:"SEID"`
			KID  string `json:"KID"`
		} `json:"cookie"`
	} `json:"data"`
}

// LoginWithQRCode runs an interactive 115 App QR-code login in the terminal and
// saves the resulting independent-device session cookie to sessionPath.
func LoginWithQRCode(appType, sessionPath string, out io.Writer) (*Session, error) {
	if appType == "" {
		appType = "alipaymini" // Independent mini-program channel (won't kick tv/zinora, mac, mobile, or web)
	}
	client := &http.Client{Timeout: 35 * time.Second}

	// 1. Fetch QR token
	req, err := http.NewRequest(http.MethodGet, "https://qrcodeapi.115.com/api/1.0/web/1.0/token", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", defaultUserAgent)
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request 115 QR token: %w", err)
	}
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()

	var tok qrTokenResp
	if err := json.Unmarshal(raw, &tok); err != nil || tok.State != 1 || tok.Data.UID == "" {
		return nil, fmt.Errorf("failed to obtain 115 QR token: %s", strings.TrimSpace(string(raw)))
	}

	// 2. Render compact terminal QR code
	qr, err := qrcode.New(tok.Data.QRCode, qrcode.Medium)
	if err != nil {
		return nil, fmt.Errorf("render qr code: %w", err)
	}
	fmt.Fprintf(out, "\n请打开手机 115 官方 App 扫描下方二维码登录（设备类型: %s，不互踢网页端）：\n\n", appType)
	fmt.Fprintln(out, qr.ToSmallString(false))
	fmt.Fprintf(out, "二维码内容: %s\n等待扫码中...\n", tok.Data.QRCode)

	// 3. Poll scan status
	lastStatus := -99
	for {
		statusURL := fmt.Sprintf(
			"https://qrcodeapi.115.com/get/status/?uid=%s&time=%d&sign=%s",
			url.QueryEscape(tok.Data.UID),
			tok.Data.Time,
			url.QueryEscape(tok.Data.Sign),
		)
		sReq, _ := http.NewRequest(http.MethodGet, statusURL, nil)
		sReq.Header.Set("User-Agent", defaultUserAgent)
		sResp, err := client.Do(sReq)
		if err != nil {
			time.Sleep(2 * time.Second)
			continue
		}
		sRaw, _ := io.ReadAll(sResp.Body)
		_ = sResp.Body.Close()

		var st qrStatusResp
		if err := json.Unmarshal(sRaw, &st); err != nil {
			time.Sleep(2 * time.Second)
			continue
		}
		if st.Data.Status != lastStatus {
			lastStatus = st.Data.Status
			switch st.Data.Status {
			case 1:
				fmt.Fprintln(out, "已扫码，请在手机 115 App 上点击「确认登录」...")
			case 2:
				fmt.Fprintln(out, "已确认登录，正在换取会话凭证...")
			case -1:
				return nil, fmt.Errorf("二维码已过期，请重新运行 login")
			case -2:
				return nil, fmt.Errorf("用户取消了扫码登录")
			}
		}
		if st.Data.Status == 2 {
			break
		}
		time.Sleep(1500 * time.Millisecond)
	}

	// 4. Exchange confirmed QR UID for session cookie
	loginURL := fmt.Sprintf("https://passportapi.115.com/app/1.0/%s/1.0/login/qrcode", url.PathEscape(appType))
	form := url.Values{}
	form.Set("account", tok.Data.UID)
	form.Set("app", appType)

	lReq, err := http.NewRequest(http.MethodPost, loginURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	lReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	lReq.Header.Set("User-Agent", defaultUserAgent)
	lResp, err := client.Do(lReq)
	if err != nil {
		return nil, fmt.Errorf("exchange 115 QR login: %w", err)
	}
	lRaw, _ := io.ReadAll(lResp.Body)
	_ = lResp.Body.Close()

	var lr qrLoginResp
	if err := json.Unmarshal(lRaw, &lr); err != nil || lr.State != 1 || lr.Data.Cookie.UID == "" {
		return nil, fmt.Errorf("115 QR login exchange failed: %s", strings.TrimSpace(string(lRaw)))
	}

	parts := []string{
		"UID=" + lr.Data.Cookie.UID,
		"CID=" + lr.Data.Cookie.CID,
		"SEID=" + lr.Data.Cookie.SEID,
	}
	if lr.Data.Cookie.KID != "" {
		parts = append(parts, "KID="+lr.Data.Cookie.KID)
	}
	cookieStr := strings.Join(parts, "; ")

	sess := &Session{
		App:       appType,
		UserID:    strings.Trim(string(lr.Data.UserID), `"`),
		UserName:  lr.Data.UserName,
		Cookie:    cookieStr,
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}
	if err := SaveSession(sessionPath, sess); err != nil {
		return nil, fmt.Errorf("save session: %w", err)
	}
	return sess, nil
}
