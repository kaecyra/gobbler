package maintenance

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/kaecyra/gobbler/internal/settings"
)

// secretMap is a SecretReader over a map; a missing field is unset.
type secretMap map[settings.Field]string

func (m secretMap) Secret(_ context.Context, f settings.Field) (string, error) {
	v, ok := m[f]
	if !ok {
		return "", settings.ErrUnset
	}
	return v, nil
}

type unreadable struct{}

func (unreadable) Secret(context.Context, settings.Field) (string, error) {
	return "", settings.ErrUnreadable
}

const token = "s3cr3tT0ken"

func TestKumaPush(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.URL.Path+"?"+r.URL.RawQuery)
		if strings.Contains(r.URL.Path, "missing") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()
	// A closed port: the push cannot connect.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dead := "http://" + ln.Addr().String()
	_ = ln.Close()

	tests := []struct {
		name    string
		secrets SecretReader
		outcome Outcome
		set     bool
		wantErr string
		want    string
	}{
		{name: "unset pushes nothing", secrets: secretMap{}, outcome: OutcomeOK},
		{
			name:    "ok is up, replacing Kuma's defaults",
			secrets: secretMap{KumaField("sweep"): srv.URL + "/api/push/" + token + "?status=up&msg=OK&ping="},
			outcome: OutcomeOK, set: true,
			want: "/api/push/" + token + "?msg=swept+3&ping=1500&status=up",
		},
		{
			name:    "failed is down",
			secrets: secretMap{KumaField("sweep"): srv.URL + "/api/push/" + token},
			outcome: OutcomeFailed, set: true,
			want: "/api/push/" + token + "?msg=swept+3&ping=1500&status=down",
		},
		{
			name:    "a refusal is an error",
			secrets: secretMap{KumaField("sweep"): srv.URL + "/api/push/missing" + token},
			outcome: OutcomeOK, set: true, wantErr: "status 404",
			want: "/api/push/missing" + token + "?msg=swept+3&ping=1500&status=up",
		},
		{
			name:    "an unreachable monitor is an error without the URL",
			secrets: secretMap{KumaField("sweep"): dead + "/api/push/" + token},
			outcome: OutcomeOK, set: true, wantErr: "push to uptime kuma",
		},
		{name: "an unreadable URL is an error", secrets: unreadable{}, outcome: OutcomeOK, set: true, wantErr: "read push URL"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got = nil
			set, err := NewKuma(tc.secrets, nil).Push(context.Background(), "sweep", tc.outcome, "swept 3", 1500*time.Millisecond)
			if set != tc.set {
				t.Errorf("set = %v, want %v", set, tc.set)
			}
			switch {
			case tc.wantErr == "" && err != nil:
				t.Fatalf("Push: %v", err)
			case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
				t.Fatalf("Push = %v, want an error with %q", err, tc.wantErr)
			case err != nil && strings.Contains(err.Error(), token):
				t.Fatalf("error %q contains the token", err)
			}
			if tc.want == "" {
				if len(got) != 0 {
					t.Fatalf("requests = %q, want none", got)
				}
				return
			}
			if len(got) != 1 || got[0] != tc.want {
				t.Fatalf("requests = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestValidatePushURL(t *testing.T) {
	for raw, ok := range map[string]bool{
		"https://kuma.lab/api/push/abc?status=up&msg=OK&ping=": true,
		"http://10.0.0.5:3001/api/push/abc":                    true,
		"ftp://kuma.lab/api/push/abc":                          false,
		"kuma.lab/api/push/abc":                                false,
		"https://":                                             false,
		"::not a url":                                          false,
	} {
		err := ValidatePushURL(raw)
		if (err == nil) != ok {
			t.Errorf("ValidatePushURL(%q) = %v, want ok %v", raw, err, ok)
		}
		if err != nil && strings.Contains(err.Error(), "abc") {
			t.Errorf("error %q repeats the URL", err)
		}
	}
}
