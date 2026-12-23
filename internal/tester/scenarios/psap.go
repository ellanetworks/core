// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package scenarios

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/spf13/pflag"
)

const (
	PSAPAPI      = "http://10.3.0.7:5040"
	PSAPSIP      = "10.3.0.7"
	PSAPEmail    = "admin@ellanetworks.com"
	PSAPPassword = "integration-test"
	PSAPTrunk    = "ella-ims"
)

type PSAPAccess struct {
	API      string
	Email    string
	Password string
	Trunk    string
}

func DefaultPSAPAccess() PSAPAccess {
	return PSAPAccess{API: PSAPAPI, Email: PSAPEmail, Password: PSAPPassword, Trunk: PSAPTrunk}
}

func (a *PSAPAccess) BindFlags(fs *pflag.FlagSet) {
	fs.StringVar(&a.API, "psap-api", a.API, "base URL of the PSAP API")
	fs.StringVar(&a.Email, "psap-email", a.Email, "email of the PSAP user that answers the call")
	fs.StringVar(&a.Password, "psap-password", a.Password, "password of the PSAP user that answers the call")
	fs.StringVar(&a.Trunk, "psap-trunk", a.Trunk, "name of the PSAP SIP trunk the call is expected on")
}

type PSAP struct {
	API   string
	Token string
}

type PSAPCall struct {
	ID         int64  `json:"id"`
	Trunk      string `json:"trunk"`
	Service    string `json:"service"`
	Number     string `json:"number"`
	State      string `json:"state"`
	AnsweredBy string `json:"answered_by"`
}

func PSAPLogin(ctx context.Context, access PSAPAccess) (*PSAP, error) {
	var out struct {
		Token string `json:"token"`
	}

	p := &PSAP{API: access.API}
	if err := p.Do(ctx, http.MethodPost, "/api/v1/auth/login", map[string]string{"email": access.Email, "password": access.Password}, &out); err != nil {
		return nil, fmt.Errorf("log in to the PSAP: %w", err)
	}

	p.Token = out.Token

	return p, nil
}

func (p *PSAP) Do(ctx context.Context, method, path string, body, out any) error {
	var r bytes.Reader

	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}

		r = *bytes.NewReader(b)
	}

	req, err := http.NewRequestWithContext(ctx, method, p.API+path, &r)
	if err != nil {
		return err
	}

	req.Header.Set("Content-Type", "application/json")

	if p.Token != "" {
		req.Header.Set("Authorization", "Bearer "+p.Token)
	}

	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}

	defer func() { _ = res.Body.Close() }()

	if res.StatusCode == http.StatusNoContent {
		return nil
	}

	var env struct {
		Result json.RawMessage `json:"result"`
		Error  string          `json:"error"`
	}

	if err := json.NewDecoder(res.Body).Decode(&env); err != nil || res.StatusCode >= http.StatusMultipleChoices {
		return fmt.Errorf("%s %s: %d %s %v", method, path, res.StatusCode, env.Error, err)
	}

	if out != nil {
		return json.Unmarshal(env.Result, out)
	}

	return nil
}

func (p *PSAP) LastCallID(ctx context.Context) (int64, error) {
	var l struct {
		Items []PSAPCall `json:"items"`
	}

	if err := p.Do(ctx, http.MethodGet, "/api/v1/calls?order=desc&limit=1", nil, &l); err != nil {
		return 0, err
	}

	if len(l.Items) == 0 {
		return 0, nil
	}

	return l.Items[0].ID, nil
}

func (p *PSAP) NextCall(ctx context.Context, after int64) (PSAPCall, error) {
	var l struct {
		Items []PSAPCall `json:"items"`
	}

	if err := p.Do(ctx, http.MethodGet, fmt.Sprintf("/api/v1/calls?after=%d&limit=1&wait=15", after), nil, &l); err != nil {
		return PSAPCall{}, err
	}

	if len(l.Items) == 0 {
		return PSAPCall{}, fmt.Errorf("no call at the PSAP")
	}

	return l.Items[0], nil
}

func (p *PSAP) WaitState(ctx context.Context, id int64, want string) (PSAPCall, error) {
	var c PSAPCall

	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if err := p.Do(ctx, http.MethodGet, fmt.Sprintf("/api/v1/calls/%d", id), nil, &c); err != nil {
			return c, err
		}

		if c.State == want {
			return c, nil
		}
	}

	return c, fmt.Errorf("PSAP call %d is %s, want %s", id, c.State, want)
}

const BrowserOffer = "v=0\r\no=- 1 1 IN IP4 127.0.0.1\r\ns=-\r\nt=0 0\r\na=group:BUNDLE 0\r\n" +
	"m=audio 9 UDP/TLS/RTP/SAVPF 0\r\nc=IN IP4 127.0.0.1\r\na=mid:0\r\na=ice-ufrag:ellacore\r\n" +
	"a=ice-pwd:ellacoreellacoreellacor\r\n" +
	"a=fingerprint:sha-256 00:11:22:33:44:55:66:77:88:99:AA:BB:CC:DD:EE:FF:00:11:22:33:44:55:66:77:88:99:AA:BB:CC:DD:EE:FF\r\n" +
	"a=setup:actpass\r\na=sendrecv\r\na=rtcp-mux\r\na=rtpmap:0 PCMU/8000\r\n" +
	"a=candidate:1 1 udp 2130706431 127.0.0.1 9 typ host\r\na=end-of-candidates\r\n"

func (p *PSAP) Answer(ctx context.Context, id int64) error {
	return p.Do(ctx, http.MethodPost, fmt.Sprintf("/api/v1/calls/%d/answer", id), map[string]string{"sdp": BrowserOffer}, nil)
}

type PSAPText struct {
	ID              int64  `json:"id"`
	Direction       string `json:"direction"`
	Number          string `json:"number"`
	EmergencyNumber string `json:"emergency_number"`
	SMSC            string `json:"smsc"`
	Text            string `json:"text"`
	Status          string `json:"status"`
}

func (p *PSAP) LastTextID(ctx context.Context) (int64, error) {
	var l struct {
		Items []PSAPText `json:"items"`
	}

	if err := p.Do(ctx, http.MethodGet, "/api/v1/texts?order=desc&limit=1", nil, &l); err != nil {
		return 0, err
	}

	if len(l.Items) == 0 {
		return 0, nil
	}

	return l.Items[0].ID, nil
}

func (p *PSAP) NextText(ctx context.Context, after int64) (PSAPText, error) {
	var l struct {
		Items []PSAPText `json:"items"`
	}

	if err := p.Do(ctx, http.MethodGet, fmt.Sprintf("/api/v1/texts?direction=in&after=%d&limit=1&wait=15", after), nil, &l); err != nil {
		return PSAPText{}, err
	}

	if len(l.Items) == 0 {
		return PSAPText{}, fmt.Errorf("no text at the PSAP")
	}

	return l.Items[0], nil
}

func (p *PSAP) SendText(ctx context.Context, to, text string) (PSAPText, error) {
	var sent PSAPText

	err := p.Do(ctx, http.MethodPost, "/api/v1/texts", map[string]string{"to": to, "text": text}, &sent)

	return sent, err
}
