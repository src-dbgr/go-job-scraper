package app

import (
	"job-scraper/internal/alerts"
	"job-scraper/internal/config"
	"job-scraper/internal/services"
	"job-scraper/internal/storage"

	"github.com/rs/zerolog/log"
)

// alertsOption returns the option that hands the jobs of every run to the job alerts,
// or nil if no profile or no channel is configured.
func alertsOption(cfg *config.Config, store storage.Storage) services.Option {
	a := cfg.Alerts
	if len(a.Profiles) == 0 {
		return nil
	}
	channels := alerts.NewChannels(a, alerts.NewHTTPClient(cfg))
	if len(channels) == 0 {
		log.Warn().Int("profiles", len(a.Profiles)).
			Msg("Alert profiles are configured but no channel (alerts.ntfy.topic, alerts.webhook.url); no alert is sent")
		return nil
	}
	names := make([]string, 0, len(channels))
	for _, ch := range channels {
		names = append(names, ch.Name())
	}
	alertStore, ok := store.(storage.AlertStore)
	if !ok {
		log.Warn().Msg("Storage keeps no alert records; a job may be reported more than once")
	}
	log.Info().Int("profiles", len(a.Profiles)).Strs("channels", names).Msg("Job alerts enabled")
	return services.WithNewJobsHandler(alerts.New(a, channels, alertStore))
}
