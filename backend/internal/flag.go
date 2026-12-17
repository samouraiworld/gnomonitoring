package internal

import "flag"

var (
	DisableReport *bool
	EnableDebug   *bool
	// CheckConfig makes the server load and validate config.yaml, then exit:
	// 0 when it would start, 1 with the reason otherwise. It opens no database
	// and makes no network request, so it can run against a production config
	// before a deploy.
	CheckConfig *bool
)

func InitFlags() {
	DisableReport = flag.Bool("disable-report", false, "Disable the daily report scheduler")
	CheckConfig = flag.Bool("check-config", false,
		"Validate config.yaml as at startup, then exit (0: valid, 1: invalid); opens no database")

	flag.Parse()
}
