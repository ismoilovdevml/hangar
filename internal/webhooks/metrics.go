package webhooks

import "github.com/prometheus/client_golang/prometheus"

// Webhook metrics, registered on the node's registry by RegisterMetrics.
var (
	attemptsTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "hangar_webhook_attempts_total",
		Help: "Webhook delivery attempts by result: succeeded, retrying (failed, will be retried) or failed (failed for good). Test pings are not counted.",
	}, []string{"result"})
	disabledTotal = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "hangar_webhooks_auto_disabled_total",
		Help: "Webhooks disabled automatically after too many failed deliveries in a row.",
	})
)

// RegisterMetrics adds the webhook metrics to r. Registering twice is not
// an error.
func RegisterMetrics(r prometheus.Registerer) error {
	for _, c := range []prometheus.Collector{attemptsTotal, disabledTotal} {
		if err := r.Register(c); err != nil {
			if _, ok := err.(prometheus.AlreadyRegisteredError); !ok { //nolint:errorlint // Register returns the value type
				return err
			}
		}
	}
	return nil
}
