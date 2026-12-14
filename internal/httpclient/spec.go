package httpclient

import (
	utls "github.com/refraction-networking/utls"
)

// chromeSpec builds a uTLS ClientHelloSpec matching curl_cffi's native
// Chrome fingerprint for the given major (JA4-verified against
// tls.peet.ws during Phase 2):
//
//   - 136/142/145/146: t13d1516h2_8daaf6152771_d8a2da3f94cd
//   - 150/151:         t13d1516h2_8daaf6152771_806a8c22fdea (ML-DSA sigalgs prepended)
//   - 152:             t13d1517h2_8daaf6152771_cb7bf5808d99 (adds ext 0xca34)
//
// The base is utls' HelloChrome_131 spec; per-major deltas are the ALPS
// codepoint swap (17513 → 17613 in Chrome 136), the 150+ signature
// algorithms, and the 152 extension.
func chromeSpec(major string, http2 bool, tlsMin, tlsMax uint16) *utls.ClientHelloSpec {
	base, err := utls.UTLSIdToSpec(utls.HelloChrome_131)
	if err != nil {
		return &utls.ClientHelloSpec{
			CipherSuites:       []uint16{utls.TLS_AES_128_GCM_SHA256, utls.TLS_AES_256_GCM_SHA384, utls.TLS_CHACHA20_POLY1305_SHA256},
			CompressionMethods: []uint8{0},
			Extensions:         []utls.TLSExtension{&utls.SNIExtension{}},
			TLSVersMin:         utls.VersionTLS12,
			TLSVersMax:         utls.VersionTLS13,
		}
	}
	spec := base
	exts := make([]utls.TLSExtension, 0, len(base.Extensions)+1)
	for _, ext := range base.Extensions {
		switch e := ext.(type) {
		case *utls.ApplicationSettingsExtension:
			if !http2 {
				continue // ALPS is h2-only
			}
			exts = append(exts, &utls.ApplicationSettingsExtensionNew{SupportedProtocols: e.SupportedProtocols})
		case *utls.SignatureAlgorithmsExtension:
			if majorNumAtLeast(major, 150) {
				e.SupportedSignatureAlgorithms = sigalgs150Plus()
			} else {
				e.SupportedSignatureAlgorithms = sigalgs136()
			}
			exts = append(exts, e)
		case *utls.ALPNExtension:
			if !http2 {
				e.AlpnProtocols = []string{"http/1.1"}
			}
			exts = append(exts, e)
		default:
			exts = append(exts, ext)
		}
	}
	if major == "152" {
		exts = append(exts, &utls.GenericExtension{Id: 0xca34, Data: []byte{0x00}})
	}
	spec.Extensions = exts
	if tlsMin != 0 {
		spec.TLSVersMin = tlsMin
	}
	if tlsMax != 0 {
		spec.TLSVersMax = tlsMax
	}
	out := spec
	return &out
}

func majorNumAtLeast(major string, min int) bool {
	n := 0
	for _, c := range major {
		if c < '0' || c > '9' {
			break
		}
		n = n*10 + int(c-'0')
	}
	return n >= min
}

func sigalgs136() []utls.SignatureScheme {
	return []utls.SignatureScheme{
		utls.ECDSAWithP256AndSHA256, // 0x0403
		utls.PSSWithSHA256,          // 0x0804
		utls.PKCS1WithSHA256,        // 0x0401
		utls.ECDSAWithP384AndSHA384, // 0x0503
		utls.PSSWithSHA384,          // 0x0805
		utls.PKCS1WithSHA384,        // 0x0501
		utls.PSSWithSHA512,          // 0x0806
		utls.PKCS1WithSHA512,        // 0x0601
	}
}

func sigalgs150Plus() []utls.SignatureScheme {
	return append([]utls.SignatureScheme{
		utls.SignatureScheme(0x0904), // ML-DSA-44
		utls.SignatureScheme(0x0905), // ML-DSA-65
		utls.SignatureScheme(0x0906), // ML-DSA-87
	}, sigalgs136()...)
}
