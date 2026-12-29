CREATE TABLE IF NOT EXISTS schema_meta (
	key TEXT PRIMARY KEY,
	value TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS users (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	username TEXT UNIQUE NOT NULL,
	password_hash TEXT NOT NULL,
	role TEXT NOT NULL DEFAULT 'member',
	totp_secret TEXT,
	totp_enabled INTEGER NOT NULL DEFAULT 0,
	recovery_key_hash TEXT NOT NULL DEFAULT '',
	weekly_quota INTEGER NOT NULL DEFAULT 5,
	auto_approve INTEGER NOT NULL DEFAULT 0,
	max_rating TEXT NOT NULL DEFAULT 'PG',
	disabled INTEGER NOT NULL DEFAULT 0,
	email TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS user_invites (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	code_hash TEXT UNIQUE NOT NULL,
	code_prefix TEXT NOT NULL,
	label TEXT NOT NULL DEFAULT '',
	email TEXT NOT NULL DEFAULT '',
	role TEXT NOT NULL DEFAULT 'member' CHECK(role IN ('member','kid')),
	weekly_quota INTEGER NOT NULL DEFAULT 5,
	auto_approve INTEGER NOT NULL DEFAULT 0,
	max_rating TEXT NOT NULL DEFAULT 'PG',
	max_uses INTEGER NOT NULL DEFAULT 1 CHECK(max_uses BETWEEN 1 AND 50),
	uses INTEGER NOT NULL DEFAULT 0,
	revoked INTEGER NOT NULL DEFAULT 0,
	expires_at INTEGER NOT NULL,
	created_by INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL,
	CHECK(NOT (role = 'kid' AND auto_approve = 1))
);

CREATE TABLE IF NOT EXISTS identities (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	provider TEXT NOT NULL,
	subject TEXT NOT NULL,
	created_at TEXT NOT NULL,
	UNIQUE(provider, subject)
);

CREATE TABLE IF NOT EXISTS sessions (
	token_hash TEXT PRIMARY KEY,
	user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	created_at TEXT NOT NULL,
	expires_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS api_keys (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	name TEXT NOT NULL,
	prefix TEXT NOT NULL,
	key_hash TEXT UNIQUE NOT NULL,
	scopes TEXT NOT NULL DEFAULT 'read',
	created_at TEXT NOT NULL,
	last_used_at TEXT
);

CREATE TABLE IF NOT EXISTS passkey_users (
	user_id INTEGER PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
	user_handle BLOB NOT NULL UNIQUE,
	created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS passkeys (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	credential_id BLOB NOT NULL UNIQUE,
	public_key BLOB NOT NULL,
	algorithm INTEGER NOT NULL,
	sign_count INTEGER NOT NULL DEFAULT 0,
	backup_eligible INTEGER NOT NULL DEFAULT 0,
	backed_up INTEGER NOT NULL DEFAULT 0,
	clone_warning INTEGER NOT NULL DEFAULT 0,
	rp_id TEXT NOT NULL,
	origin TEXT NOT NULL,
	name TEXT NOT NULL,
	created_at TEXT NOT NULL,
	last_used_at TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_passkeys_user ON passkeys(user_id);

CREATE TABLE IF NOT EXISTS settings (
	namespace TEXT NOT NULL,
	key TEXT NOT NULL,
	value_json TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	PRIMARY KEY (namespace, key)
);

CREATE TABLE IF NOT EXISTS jobs (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	kind TEXT NOT NULL,
	payload_json TEXT NOT NULL DEFAULT '{}',
	state TEXT NOT NULL DEFAULT 'queued',
	priority INTEGER NOT NULL DEFAULT 0,
	attempts INTEGER NOT NULL DEFAULT 0,
	max_attempts INTEGER NOT NULL DEFAULT 3,
	run_after TEXT NOT NULL,
	lease_until TEXT,
	lease_token TEXT NOT NULL DEFAULT '',
	idempotency_key TEXT UNIQUE,
	last_error TEXT,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_jobs_state_run_after ON jobs(state, run_after);

CREATE TABLE IF NOT EXISTS titles (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	media_type TEXT NOT NULL DEFAULT 'movie',
	tmdb_id INTEGER,
	tvdb_id INTEGER,
	anidb_id INTEGER,
	title TEXT NOT NULL,
	year INTEGER NOT NULL DEFAULT 0,
	overview TEXT NOT NULL DEFAULT '',
	poster_url TEXT NOT NULL DEFAULT '',
	monitored INTEGER NOT NULL DEFAULT 1,
	pinned INTEGER NOT NULL DEFAULT 0,
	pinned_at TEXT NOT NULL DEFAULT '',
	pinned_by INTEGER NOT NULL DEFAULT 0,
	meta_synced_at TEXT NOT NULL DEFAULT '',
	profile TEXT NOT NULL DEFAULT 'any',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_titles_media_tmdb ON titles(media_type, tmdb_id) WHERE tmdb_id IS NOT NULL AND tmdb_id > 0;
CREATE INDEX IF NOT EXISTS idx_titles_media_tmdb_lookup ON titles(media_type, tmdb_id) WHERE tmdb_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_titles_media_tvdb ON titles(media_type, tvdb_id) WHERE tvdb_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_titles_media_id ON titles(media_type, id DESC);
CREATE INDEX IF NOT EXISTS idx_titles_media_year ON titles(media_type, year);

CREATE TABLE IF NOT EXISTS slots (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	title_id INTEGER NOT NULL REFERENCES titles(id) ON DELETE CASCADE,
	label TEXT NOT NULL,
	profile TEXT NOT NULL DEFAULT 'any',
	edition TEXT NOT NULL DEFAULT 'Standard',
	status TEXT NOT NULL DEFAULT 'missing',
	file_path TEXT NOT NULL DEFAULT '',
	file_size_bytes INTEGER NOT NULL DEFAULT 0,
	measured_quality TEXT NOT NULL DEFAULT '',
	last_searched_at TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	UNIQUE(title_id, label)
);

CREATE INDEX IF NOT EXISTS idx_slots_file_path ON slots(file_path);

CREATE TABLE IF NOT EXISTS network_ledger (
	host TEXT PRIMARY KEY,
	purpose TEXT NOT NULL,
	request_count INTEGER NOT NULL DEFAULT 1,
	last_contacted_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS indexers (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	name TEXT NOT NULL,
	protocol TEXT NOT NULL DEFAULT 'torznab',
	base_url TEXT NOT NULL,
	api_key TEXT NOT NULL DEFAULT '',
	enabled INTEGER NOT NULL DEFAULT 1,
	auto_hunt INTEGER NOT NULL DEFAULT 1,
	health_status TEXT NOT NULL DEFAULT 'unknown',
	consecutive_failures INTEGER NOT NULL DEFAULT 0,
	cooldown_until TEXT,
	last_error TEXT NOT NULL DEFAULT '',
	last_checked_at TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS episodes (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	title_id INTEGER NOT NULL REFERENCES titles(id) ON DELETE CASCADE,
	season_number INTEGER NOT NULL DEFAULT 1,
	episode_number INTEGER NOT NULL DEFAULT 1,
	absolute_number INTEGER NOT NULL DEFAULT 0,
	anidb_episode TEXT NOT NULL DEFAULT '',
	scene_season INTEGER NOT NULL DEFAULT 0,
	scene_episode INTEGER NOT NULL DEFAULT 0,
	name TEXT NOT NULL DEFAULT '',
	air_date TEXT NOT NULL DEFAULT '',
	overview TEXT NOT NULL DEFAULT '',
	meta_locked INTEGER NOT NULL DEFAULT 0,
	status TEXT NOT NULL DEFAULT 'missing',
	file_path TEXT NOT NULL DEFAULT '',
	file_size_bytes INTEGER NOT NULL DEFAULT 0,
	measured_quality TEXT NOT NULL DEFAULT '',
	last_searched_at TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	UNIQUE(title_id, season_number, episode_number)
);

CREATE INDEX IF NOT EXISTS idx_episodes_air_date ON episodes(air_date);
CREATE INDEX IF NOT EXISTS idx_episodes_file_path ON episodes(file_path);

CREATE TABLE IF NOT EXISTS download_clients (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	name TEXT NOT NULL,
	kind TEXT NOT NULL, -- sabnzbd | qbittorrent | nzbget | transmission
	base_url TEXT NOT NULL,
	username TEXT NOT NULL DEFAULT '',
	secret TEXT NOT NULL DEFAULT '',
	category TEXT NOT NULL DEFAULT 'vibarr',
	enabled INTEGER NOT NULL DEFAULT 1,
	priority INTEGER NOT NULL DEFAULT 0, -- routing level, 1 = tried first; 0 = not assigned yet
	weight INTEGER NOT NULL DEFAULT 1,
	provider_role TEXT NOT NULL DEFAULT 'primary', -- vibarr_usenet rows: primary | backup
	route_credit INTEGER NOT NULL DEFAULT 0,
	max_active INTEGER NOT NULL DEFAULT 0,
	min_size_gb INTEGER NOT NULL DEFAULT 0,
	max_size_gb INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS downloads (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	title_id INTEGER REFERENCES titles(id) ON DELETE SET NULL,
	slot_id INTEGER REFERENCES slots(id) ON DELETE SET NULL,
	episode_id INTEGER REFERENCES episodes(id) ON DELETE SET NULL,
	client_id INTEGER REFERENCES download_clients(id) ON DELETE SET NULL,
	client_name TEXT NOT NULL DEFAULT '',
	release_title TEXT NOT NULL,
	protocol TEXT NOT NULL DEFAULT 'usenet',
	external_id TEXT NOT NULL DEFAULT '',
	dispatched INTEGER NOT NULL DEFAULT 0,
	state TEXT NOT NULL DEFAULT 'grabbed', -- grabbed | downloading | completed | stable | unpacked | imported | failed | blocked
	progress_pct REAL NOT NULL DEFAULT 0,
	size_bytes INTEGER NOT NULL DEFAULT 0,
	staging_path TEXT NOT NULL DEFAULT '',
	final_path TEXT NOT NULL DEFAULT '',
	last_error TEXT NOT NULL DEFAULT '',
	local_fault INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_downloads_client_ext ON downloads(client_id, lower(external_id));
CREATE INDEX IF NOT EXISTS idx_downloads_state ON downloads(state);
CREATE INDEX IF NOT EXISTS idx_downloads_title_state ON downloads(title_id, state);

-- One row per failed download that a replacement release was searched for. Rows go when their
-- download row is pruned, so the table never outgrows the download history.
CREATE TABLE IF NOT EXISTS download_recovery_attempts (
	download_id INTEGER PRIMARY KEY REFERENCES downloads(id) ON DELETE CASCADE,
	target_kind TEXT NOT NULL,
	target_id INTEGER NOT NULL,
	origin TEXT NOT NULL DEFAULT 'automatic', -- automatic | manual
	outcome TEXT NOT NULL, -- grabbed | no_release | error | skipped
	detail TEXT NOT NULL DEFAULT '',
	release_title TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_download_recovery_target ON download_recovery_attempts(target_kind, target_id, created_at);

CREATE TABLE IF NOT EXISTS requests (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	requested_by TEXT NOT NULL,
	user_id INTEGER NOT NULL DEFAULT 0,
	media_type TEXT NOT NULL DEFAULT 'movie',
	tmdb_id INTEGER NOT NULL DEFAULT 0,
	title TEXT NOT NULL,
	year INTEGER NOT NULL DEFAULT 0,
	status TEXT NOT NULL DEFAULT 'pending', -- pending | approved | denied | fulfilled
	notes TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_requests_media_tmdb_status ON requests(media_type, tmdb_id, status);

CREATE TABLE IF NOT EXISTS webhooks (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	name TEXT NOT NULL,
	kind TEXT NOT NULL DEFAULT 'generic', -- generic | discord | homeassistant
	url TEXT NOT NULL,
	events_csv TEXT NOT NULL DEFAULT '*',
	enabled INTEGER NOT NULL DEFAULT 1,
	last_status INTEGER NOT NULL DEFAULT 0,
	last_error TEXT NOT NULL DEFAULT '',
	last_sent_at TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS media_blacklist (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	scope TEXT NOT NULL DEFAULT 'global',
	username TEXT NOT NULL DEFAULT '',
	tmdb_id INTEGER NOT NULL,
	media_type TEXT NOT NULL DEFAULT 'movie',
	title TEXT NOT NULL,
	year INTEGER NOT NULL DEFAULT 0,
	poster_url TEXT NOT NULL DEFAULT '',
	reason TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	UNIQUE(scope, username, tmdb_id, media_type)
);

CREATE TABLE IF NOT EXISTS external_apps (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	app_type TEXT NOT NULL,
	name TEXT NOT NULL,
	base_url TEXT NOT NULL,
	api_key TEXT NOT NULL DEFAULT '',
	enabled INTEGER NOT NULL DEFAULT 1,
	status TEXT NOT NULL DEFAULT 'untested',
	version_detected TEXT NOT NULL DEFAULT '',
	last_error TEXT NOT NULL DEFAULT '',
	last_checked_at TEXT,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS release_blocklist (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	release_title TEXT NOT NULL,
	indexer_name TEXT NOT NULL DEFAULT '',
	media_type TEXT NOT NULL DEFAULT 'movie',
	reason TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_release_blocklist_title ON release_blocklist(lower(release_title));

CREATE TABLE IF NOT EXISTS swaparr_strikes (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	client_id INTEGER NOT NULL,
	external_id TEXT NOT NULL,
	release_title TEXT NOT NULL,
	strikes INTEGER NOT NULL DEFAULT 1,
	last_reason TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL DEFAULT 'watching', -- watching | swapped | dry_run_hit
	updated_at TEXT NOT NULL,
	UNIQUE(client_id, external_id)
);

CREATE TABLE IF NOT EXISTS kids_allowlist (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	kid_user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	media_type TEXT NOT NULL DEFAULT 'movie',
	tmdb_id INTEGER NOT NULL,
	title TEXT NOT NULL,
	year INTEGER NOT NULL DEFAULT 0,
	poster_url TEXT NOT NULL DEFAULT '',
	added_by INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL,
	UNIQUE(kid_user_id, media_type, tmdb_id)
);

CREATE TABLE IF NOT EXISTS kids_title_allowlist (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	kid_user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	title_id INTEGER NOT NULL REFERENCES titles(id) ON DELETE CASCADE,
	added_by INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL,
	UNIQUE(kid_user_id, title_id)
);

CREATE TABLE IF NOT EXISTS sports_events (
	title_id INTEGER PRIMARY KEY REFERENCES titles(id) ON DELETE CASCADE,
	sport TEXT NOT NULL DEFAULT 'other',
	league TEXT NOT NULL,
	event_date TEXT NOT NULL,
	participants TEXT NOT NULL DEFAULT '',
	round_label TEXT NOT NULL DEFAULT '',
	search_query TEXT NOT NULL DEFAULT '',
	profile_id TEXT NOT NULL DEFAULT 'any',
	status TEXT NOT NULL DEFAULT 'upcoming',
	last_searched_at TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_sports_events_date ON sports_events(event_date);

CREATE TABLE IF NOT EXISTS sports_event_candidates (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	title_id INTEGER NOT NULL REFERENCES titles(id) ON DELETE CASCADE,
	indexer_id INTEGER NOT NULL DEFAULT 0,
	indexer_name TEXT NOT NULL DEFAULT '',
	release_title TEXT NOT NULL,
	link TEXT NOT NULL,
	protocol TEXT NOT NULL DEFAULT 'torznab',
	size_gb REAL NOT NULL DEFAULT 0,
	score INTEGER NOT NULL DEFAULT 0,
	rejected_reason TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS creator_channels (
	title_id INTEGER PRIMARY KEY REFERENCES titles(id) ON DELETE CASCADE,
	platform TEXT NOT NULL DEFAULT 'youtube',
	channel_key TEXT NOT NULL,
	channel_url TEXT NOT NULL,
	folder_slug TEXT NOT NULL UNIQUE,
	max_videos INTEGER NOT NULL DEFAULT 25 CHECK (max_videos BETWEEN 1 AND 500),
	quality TEXT NOT NULL DEFAULT '1080p' CHECK (quality IN ('best','1080p','720p','480p','audio')),
	keep_subtitles INTEGER NOT NULL DEFAULT 0,
	sync_state TEXT NOT NULL DEFAULT 'idle',
	last_synced_at TEXT NOT NULL DEFAULT '',
	last_archived_at TEXT NOT NULL DEFAULT '',
	archived_count INTEGER NOT NULL DEFAULT 0,
	last_error TEXT NOT NULL DEFAULT '',
	UNIQUE(platform, channel_key)
);

CREATE TABLE IF NOT EXISTS channel_items (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	title_id INTEGER NOT NULL REFERENCES titles(id) ON DELETE CASCADE,
	video_id TEXT NOT NULL,
	name TEXT NOT NULL DEFAULT '',
	upload_date TEXT NOT NULL DEFAULT '',
	duration_s INTEGER NOT NULL DEFAULT 0,
	thumbnail_url TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL DEFAULT 'discovered',
	file_path TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	UNIQUE(title_id, video_id)
);

CREATE TABLE IF NOT EXISTS watch_progress (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	rel_path TEXT NOT NULL,
	title_id INTEGER REFERENCES titles(id) ON DELETE SET NULL,
	episode_id INTEGER REFERENCES episodes(id) ON DELETE SET NULL,
	media_type TEXT NOT NULL DEFAULT '',
	tmdb_id INTEGER NOT NULL DEFAULT 0,
	position_s REAL NOT NULL DEFAULT 0 CHECK (position_s >= 0),
	duration_s REAL NOT NULL DEFAULT 0 CHECK (duration_s >= 0),
	completed INTEGER NOT NULL DEFAULT 0,
	updated_at TEXT NOT NULL,
	UNIQUE(user_id, rel_path)
);

CREATE INDEX IF NOT EXISTS idx_watch_progress_user_updated ON watch_progress(user_id, updated_at DESC);
CREATE INDEX IF NOT EXISTS idx_watch_progress_rel ON watch_progress(rel_path, updated_at);

CREATE TABLE IF NOT EXISTS cleanup_rules (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	name TEXT NOT NULL,
	enabled INTEGER NOT NULL DEFAULT 1,
	media_scope TEXT NOT NULL DEFAULT 'movie' CHECK (media_scope IN ('movie','tv','both')),
	match_profiles_csv TEXT NOT NULL DEFAULT 'any',
	match_resolutions_csv TEXT NOT NULL DEFAULT '1080p,720p',
	min_days_since_watched INTEGER NOT NULL DEFAULT 30 CHECK (min_days_since_watched >= 1),
	min_days_since_added INTEGER NOT NULL DEFAULT 14 CHECK (min_days_since_added >= 0),
	require_watched INTEGER NOT NULL DEFAULT 1,
	watched_scope TEXT NOT NULL DEFAULT 'any' CHECK (watched_scope IN ('any','all_adults')),
	keep_4k INTEGER NOT NULL DEFAULT 1,
	protect_kids INTEGER NOT NULL DEFAULT 1,
	keep_last_copy INTEGER NOT NULL DEFAULT 1,
	max_items_per_run INTEGER NOT NULL DEFAULT 50 CHECK (max_items_per_run BETWEEN 1 AND 1000),
	max_bytes_per_run INTEGER NOT NULL DEFAULT 0,
	dry_run INTEGER NOT NULL DEFAULT 1,
	last_run_at TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS cleanup_runs (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	rule_id INTEGER NOT NULL DEFAULT 0,
	rule_name TEXT NOT NULL DEFAULT '',
	trigger TEXT NOT NULL DEFAULT 'manual' CHECK (trigger IN ('manual','schedule')),
	mode TEXT NOT NULL DEFAULT 'preview' CHECK (mode IN ('preview','apply')),
	state TEXT NOT NULL DEFAULT 'running' CHECK (state IN ('running','ok','partial','failed')),
	preview_run_id INTEGER NOT NULL DEFAULT 0,
	candidates INTEGER NOT NULL DEFAULT 0,
	protected INTEGER NOT NULL DEFAULT 0,
	deleted INTEGER NOT NULL DEFAULT 0,
	bytes_candidate INTEGER NOT NULL DEFAULT 0,
	bytes_reclaimed INTEGER NOT NULL DEFAULT 0,
	error TEXT NOT NULL DEFAULT '',
	requested_by INTEGER NOT NULL DEFAULT 0,
	started_at TEXT NOT NULL,
	finished_at TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_cleanup_runs_started ON cleanup_runs(started_at DESC);

CREATE TABLE IF NOT EXISTS cleanup_run_items (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	run_id INTEGER NOT NULL REFERENCES cleanup_runs(id) ON DELETE CASCADE,
	kind TEXT NOT NULL CHECK (kind IN ('slot','episode')),
	item_id INTEGER NOT NULL,
	title_id INTEGER NOT NULL DEFAULT 0,
	title_name TEXT NOT NULL DEFAULT '',
	item_label TEXT NOT NULL DEFAULT '',
	rel_path TEXT NOT NULL,
	size_bytes INTEGER NOT NULL DEFAULT 0,
	resolution TEXT NOT NULL DEFAULT '',
	last_watched_at TEXT NOT NULL DEFAULT '',
	action TEXT NOT NULL,
	reason TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_cleanup_items_run ON cleanup_run_items(run_id);

CREATE TABLE IF NOT EXISTS schedules (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	task TEXT NOT NULL UNIQUE CHECK (task IN ('disk_sweep','swaparr_sweep','verified_backup','smart_cleanup','creator_sync','missing_hunt')),
	enabled INTEGER NOT NULL DEFAULT 1,
	preset TEXT NOT NULL CHECK (preset IN ('every_5m','every_15m','every_30m','hourly','every_6h','daily','weekly')),
	at_hour INTEGER NOT NULL DEFAULT 3 CHECK (at_hour BETWEEN 0 AND 23),
	at_minute INTEGER NOT NULL DEFAULT 30 CHECK (at_minute BETWEEN 0 AND 59),
	weekday INTEGER NOT NULL DEFAULT 0 CHECK (weekday BETWEEN 0 AND 6),
	payload_json TEXT NOT NULL DEFAULT '{}',
	last_run_at TEXT NOT NULL DEFAULT '',
	last_status TEXT NOT NULL DEFAULT 'never',
	last_error TEXT NOT NULL DEFAULT '',
	last_summary TEXT NOT NULL DEFAULT '',
	last_duration_ms INTEGER NOT NULL DEFAULT 0,
	next_run_at TEXT NOT NULL,
	running_until TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_schedules_due ON schedules(enabled, next_run_at);

CREATE TABLE IF NOT EXISTS transcode_jobs (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	job_id INTEGER NOT NULL DEFAULT 0,
	rel_path TEXT NOT NULL,
	output_rel_path TEXT NOT NULL DEFAULT '',
	preset_id TEXT NOT NULL,
	hw_request TEXT NOT NULL DEFAULT 'auto' CHECK (hw_request IN ('auto','software','videotoolbox','nvenc','qsv','vaapi')),
	encoder_used TEXT NOT NULL DEFAULT '',
	options_json TEXT NOT NULL DEFAULT '{}',
	replace_original INTEGER NOT NULL DEFAULT 0 CHECK (replace_original IN (0,1)),
	state TEXT NOT NULL DEFAULT 'queued' CHECK (state IN ('queued','running','completed','failed','cancelled')),
	progress_pct REAL NOT NULL DEFAULT 0,
	fps REAL NOT NULL DEFAULT 0,
	speed REAL NOT NULL DEFAULT 0,
	eta_s INTEGER NOT NULL DEFAULT 0,
	size_before_bytes INTEGER NOT NULL DEFAULT 0,
	size_after_bytes INTEGER NOT NULL DEFAULT 0,
	error TEXT NOT NULL DEFAULT '',
	requested_by INTEGER NOT NULL DEFAULT 0,
	started_at TEXT NOT NULL DEFAULT '',
	finished_at TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_transcode_jobs_state ON transcode_jobs(state, created_at);
CREATE UNIQUE INDEX IF NOT EXISTS ux_transcode_active_path ON transcode_jobs(rel_path) WHERE state IN ('queued','running');

CREATE TABLE IF NOT EXISTS iptv_playlists (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	name TEXT NOT NULL,
	source_type TEXT NOT NULL DEFAULT 'url' CHECK (source_type IN ('url','upload')),
	url TEXT NOT NULL DEFAULT '',
	file_path TEXT NOT NULL DEFAULT '',
	enabled INTEGER NOT NULL DEFAULT 1,
	auto_refresh_hours INTEGER NOT NULL DEFAULT 24,
	last_synced_at TEXT NOT NULL DEFAULT '',
	last_error TEXT NOT NULL DEFAULT '',
	channel_count INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS iptv_channels (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	playlist_id INTEGER NOT NULL REFERENCES iptv_playlists(id) ON DELETE CASCADE,
	tvg_id TEXT NOT NULL DEFAULT '',
	name TEXT NOT NULL,
	number TEXT NOT NULL DEFAULT '',
	group_title TEXT NOT NULL DEFAULT '',
	logo_url TEXT NOT NULL DEFAULT '',
	stream_url TEXT NOT NULL,
	enabled INTEGER NOT NULL DEFAULT 1,
	kid_safe INTEGER NOT NULL DEFAULT 0,
	is_favorite INTEGER NOT NULL DEFAULT 0,
	sort_order INTEGER NOT NULL DEFAULT 0,
	updated_at TEXT NOT NULL,
	missing_since TEXT NOT NULL DEFAULT '',
	guide_shift_minutes INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_iptv_channels_playlist ON iptv_channels(playlist_id, sort_order);
CREATE INDEX IF NOT EXISTS idx_iptv_channels_tvg ON iptv_channels(tvg_id);

CREATE TABLE IF NOT EXISTS iptv_epg_sources (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	name TEXT NOT NULL,
	source_type TEXT NOT NULL DEFAULT 'url' CHECK (source_type IN ('url','upload')),
	url TEXT NOT NULL DEFAULT '',
	file_path TEXT NOT NULL DEFAULT '',
	enabled INTEGER NOT NULL DEFAULT 1,
	auto_refresh_hours INTEGER NOT NULL DEFAULT 12,
	last_synced_at TEXT NOT NULL DEFAULT '',
	last_error TEXT NOT NULL DEFAULT '',
	program_count INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	time_offset_minutes INTEGER NOT NULL DEFAULT 0
);

CREATE INDEX IF NOT EXISTS idx_downloads_slot ON downloads(slot_id, state);
CREATE INDEX IF NOT EXISTS idx_downloads_episode ON downloads(episode_id, state);
CREATE INDEX IF NOT EXISTS idx_requests_user_created ON requests(user_id, created_at);
CREATE INDEX IF NOT EXISTS idx_downloads_release_key ON downloads(lower(trim(release_title)));
