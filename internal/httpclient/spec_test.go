package httpclient

import (
	"encoding/json"
	"net/http"
	"os"
	"testing"

	utls "github.com/refraction-networking/utls"

	"github.com/fervids/Live-Recorder-Studio/internal/fingerprint"
)

func specExtensionIDs(major string) []uint16 {
	spec := chromeSpec(major, true, 0, 0)
	ids := []uint16{}
	for _, ext := range spec.Extensions {
		switch e := ext.(type) {
		case *utls.ApplicationSettingsExtensionNew:
			ids = append(ids, 17613)
		case *utls.ApplicationSettingsExtension:
			ids = append(ids, 17513)
		case *utls.GenericExtension:
			ids = append(ids, e.Id)
		case *utls.ALPNExtension:
			ids = append(ids, 16)
		case *utls.SNIExtension:
			ids = append(ids, 0)
		case *utls.SupportedVersionsExtension:
			ids = append(ids, 43)
		case *utls.SupportedCurvesExtension:
			ids = append(ids, 10)
		case *utls.SignatureAlgorithmsExtension:
			ids = append(ids, 13)
		case *utls.KeyShareExtension:
			ids = append(ids, 51)
		case *utls.PSKKeyExchangeModesExtension:
			ids = append(ids, 45)
		case *utls.UtlsCompressCertExtension:
			ids = append(ids, 27)
		case *utls.UtlsGREASEExtension:
			ids = append(ids, 0x0a0a)
		case *utls.GREASEEncryptedClientHelloExtension:
			ids = append(ids, 65037)
		case *utls.ExtendedMasterSecretExtension:
			ids = append(ids, 23)
		case *utls.RenegotiationInfoExtension:
			ids = append(ids, 65281)
		case *utls.SupportedPointsExtension:
			ids = append(ids, 11)
		case *utls.SCTExtension:
			ids = append(ids, 18)
		case *utls.StatusRequestExtension:
			ids = append(ids, 5)
		case *utls.SessionTicketExtension:
			ids = append(ids, 35)
		default:
			ids = append(ids, 9999)
		}
	}
	return ids
}

func containsID(ids []uint16, want uint16) bool {
	for _, id := range ids {
		if id == want {
			return true
		}
	}
	return false
}

func TestChromeSpecShape(t *testing.T) {
	ids136 := specExtensionIDs("136")
	if !containsID(ids136, 17613) || containsID(ids136, 17513) {
		t.Errorf("136 ALPS codepoint wrong: %v", ids136)
	}
	if !containsID(ids136, 65037) {
		t.Errorf("136 missing ECH: %v", ids136)
	}
	ids152 := specExtensionIDs("152")
	if !containsID(ids152, 0xca34) {
		t.Errorf("152 missing 0xca34: %v", ids152)
	}
	// Sigalg counts: 8 below 150, 11 from 150.
	countAlgs := func(major string) int {
		spec := chromeSpec(major, true, 0, 0)
		for _, ext := range spec.Extensions {
			if e, ok := ext.(*utls.SignatureAlgorithmsExtension); ok {
				return len(e.SupportedSignatureAlgorithms)
			}
		}
		return -1
	}
	if n := countAlgs("136"); n != 8 {
		t.Errorf("136 sigalgs = %d, want 8", n)
	}
	if n := countAlgs("150"); n != 11 {
		t.Errorf("150 sigalgs = %d, want 11", n)
	}
	if n := countAlgs("152"); n != 11 {
		t.Errorf("152 sigalgs = %d, want 11", n)
	}
}

// TestChromeSpecJA4Live hits tls.peet.ws and compares full JA4 strings with
// the curl_cffi 0.17.1 ground truth. Network-gated: set TLR_PEEET=1.
func TestChromeSpecJA4Live(t *testing.T) {
	if os.Getenv("TLR_PEEET") != "1" {
		t.Skip("set TLR_PEEET=1 to run live fingerprint check")
	}
	expected := map[string]string{
		"136": "t13d1516h2_8daaf6152771_d8a2da3f94cd",
		"142": "t13d1516h2_8daaf6152771_d8a2da3f94cd",
		"145": "t13d1516h2_8daaf6152771_d8a2da3f94cd",
		"146": "t13d1516h2_8daaf6152771_d8a2da3f94cd",
		"150": "t13d1516h2_8daaf6152771_806a8c22fdea",
		"151": "t13d1516h2_8daaf6152771_806a8c22fdea",
		"152": "t13d1517h2_8daaf6152771_cb7bf5808d99",
	}
	for major, want := range expected {
		profile := fingerprint.NewProfile(major, "en-US", "chrome"+major, true, "auto", "1234567890123456789")
		client := NewClient("", nil, profile.DeviceID, profile, nil, 10, 30)
		resp, err := client.Browser().Get("https://tls.peet.ws/api/all")
		if err != nil {
			t.Errorf("major %s: %v", major, err)
			continue
		}
		var doc struct {
			TLS struct {
				JA4 string `json:"ja4"`
			} `json:"tls"`
		}
		err = json.NewDecoder(resp.Body).Decode(&doc)
		resp.Body.Close()
		if err != nil {
			t.Errorf("major %s decode: %v", major, err)
			continue
		}
		if doc.TLS.JA4 != want {
			t.Errorf("major %s JA4 = %s, want %s", major, doc.TLS.JA4, want)
		} else {
			t.Logf("major %s JA4 ok %s", major, want)
		}
		_ = http.MethodGet
	}
}
