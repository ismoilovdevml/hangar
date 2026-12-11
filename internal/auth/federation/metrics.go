package federation

import "github.com/prometheus/client_golang/prometheus"

// exchangesTotal counts CI OIDC token exchanges, registered on the node's
// registry by RegisterMetrics.
var exchangesTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
	Name: "hangar_oidc_exchanges_total",
	Help: "CI OIDC token exchanges by result: issued, or the reason one was refused (malformed, unknown_issuer, bad_signature, expired, no_matching_policy, rate_limited, ...; error for a server-side failure).",
}, []string{"result"})

// exchangeResults are the values of the result label; anything else is
// counted as "other".
var exchangeResults = map[string]bool{
	"issued": true, "error": true, ReasonMalformed: true, ReasonUnknownIssuer: true, ReasonUnknownKey: true,
	ReasonBadSignature: true, ReasonExpired: true, ReasonNotYetValid: true, ReasonMissingClaims: true,
	ReasonNoPolicy: true, ReasonAmbiguous: true, ReasonReplayed: true, ReasonAccountRefused: true, ReasonRateLimited: true,
}

func countExchange(result string) {
	if !exchangeResults[result] {
		result = "other"
	}
	exchangesTotal.WithLabelValues(result).Inc()
}

// RegisterMetrics adds the token exchange metrics to r. Registering twice
// is not an error.
func RegisterMetrics(r prometheus.Registerer) error {
	if err := r.Register(exchangesTotal); err != nil {
		if _, ok := err.(prometheus.AlreadyRegisteredError); !ok { //nolint:errorlint // Register returns the value type
			return err
		}
	}
	return nil
}
