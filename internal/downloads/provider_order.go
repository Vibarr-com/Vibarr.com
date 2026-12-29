package downloads

// orderUsenetProviders returns the built-in downloader's providers in the order a download asks
// them for each article. The provider the download was routed to comes first, then the other
// primary providers by level, then the backup providers by level. A backup provider is therefore
// only ever asked for an article that every primary provider lacks or cannot deliver. Providers
// that are switched off are left out.
func orderUsenetProviders(all []clientCreds, routedID int64) []clientCreds {
	var routed, primaries, backups []clientCreds
	for _, c := range all {
		if !c.Enabled || c.Kind != ClientKindVibarrUsenet {
			continue
		}
		switch {
		case c.ID == routedID:
			routed = append(routed, c)
		case c.isBackupProvider():
			backups = append(backups, c)
		default:
			primaries = append(primaries, c)
		}
	}
	sortByRoutingOrder(primaries)
	sortByRoutingOrder(backups)
	return append(append(routed, primaries...), backups...)
}
