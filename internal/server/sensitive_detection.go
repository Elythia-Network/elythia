package server

import (
	"log/slog"

	coredrive "github.com/elythia-network/elythia/internal/core/drive"
	"github.com/elythia-network/elythia/internal/model"
	"github.com/elythia-network/elythia/internal/repository"
)

// wireSensitiveDetection gives driveService its sensitive media detectors and
// the settings, which are read from meta on every upload.
//
// **起動時に meta を読めなくても、必ず配線する (#4581)。** 以前は読めたときだけ配線して
// いたので、起動の瞬間の DB の失敗で、次の再起動まで自動の判定と mediaSilencedHosts が
// 効かなかった。起動時の値は、後から meta を読めなかったときの代わりにだけ使う。
func wireSensitiveDetection(driveService *coredrive.Service, metaRepo repository.MetaRepository, detector coredrive.SensitiveDetector, official *coredrive.OfficialDetector) {
	var startup coredrive.SensitiveConfig
	if m, err := metaRepo.Fetch(); err != nil {
		slog.Warn("sensitive detection: meta fetch failed at startup", "err", err)
	} else if m != nil {
		startup = sensitiveConfigFromMeta(m)
	}
	driveService.SetSensitiveDetection(detector, startup)
	driveService.SetOfficialSensitiveDetector(official)
	// 接続設定はコントロールパネルから変えられるので、使うたびに meta から読む。
	driveService.SetSensitiveSettingsProvider(func() coredrive.SensitiveSettings {
		m, err := metaRepo.Fetch()
		if err != nil || m == nil {
			return coredrive.SensitiveSettings{Config: startup}
		}
		settings := coredrive.SensitiveSettings{
			Config: sensitiveConfigFromMeta(m),
			Official: coredrive.OfficialDetectorSettings{
				TimeoutMs:           m.SensitiveMediaDetectionTimeout,
				MaxImagesPerRequest: m.SensitiveMediaDetectionMaxImagesPerRequest,
			},
		}
		if m.SensitiveMediaDetectionAPIURL != nil {
			settings.Official.APIURL = *m.SensitiveMediaDetectionAPIURL
		}
		if m.SensitiveMediaDetectionAPIKey != nil {
			settings.Official.APIKey = *m.SensitiveMediaDetectionAPIKey
		}
		return settings
	})
}

// sensitiveConfigFromMeta returns the detection mode stored in m.
func sensitiveConfigFromMeta(m *model.Meta) coredrive.SensitiveConfig {
	return coredrive.SensitiveConfig{
		Detection:            m.SensitiveMediaDetection,
		Sensitivity:          m.SensitiveMediaDetectionSensitivity,
		SetFlagAutomatically: m.SetSensitiveFlagAutomatically,
		EnableForVideos:      m.EnableSensitiveMediaDetectionForVideos,
		SilencedHosts:        m.MediaSilencedHosts,
	}
}
