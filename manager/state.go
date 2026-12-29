package main

import "time"

type ReleaseSummary struct {
	Version     string `json:"version"`
	Tag         string `json:"tag"`
	Name        string `json:"name"`
	Prerelease  bool   `json:"prerelease"`
	PublishedAt string `json:"published_at"`
	Notes       string `json:"notes"`
	HTMLURL     string `json:"html_url"`
}

type UpdateRecord struct {
	Version     string `json:"version"`
	FromVersion string `json:"from_version"`
	Status      string `json:"status"`
	Message     string `json:"message,omitempty"`
	Error       string `json:"error,omitempty"`
	StartedAt   string `json:"started_at"`
	FinishedAt  string `json:"finished_at,omitempty"`
	BackupDir   string `json:"backup_dir,omitempty"`
	RolledBack  bool   `json:"rolled_back"`
}

type PersistentState struct {
	CurrentVersion  string          `json:"current_version"`
	LatestVersion   string          `json:"latest_version"`
	UpdateAvailable bool            `json:"update_available"`
	LatestRelease   *ReleaseSummary `json:"latest_release,omitempty"`
	LastCheckAt     string          `json:"last_check_at,omitempty"`
	LastCheckError  string          `json:"last_check_error,omitempty"`
	LastUpdate      *UpdateRecord   `json:"last_update,omitempty"`
}

type StatusResponse struct {
	ShellVersion    string          `json:"shell_version"`
	CurrentVersion  string          `json:"current_version"`
	LatestVersion   string          `json:"latest_version"`
	UpdateAvailable bool            `json:"update_available"`
	Channel         string          `json:"channel"`
	Config          Config          `json:"config"`
	LatestRelease   *ReleaseSummary `json:"latest_release,omitempty"`
	LastCheckAt     string          `json:"last_check_at,omitempty"`
	LastCheckError  string          `json:"last_check_error,omitempty"`
	LastUpdate      *UpdateRecord   `json:"last_update,omitempty"`

	BackendRunning bool   `json:"backend_running"`
	BackendPID     int    `json:"backend_pid"`
	BackendVersion string `json:"backend_version"`
	BackendError   string `json:"backend_error"`

	Updating       bool   `json:"updating"`
	UpdateStage    string `json:"update_stage"`
	UpdateProgress string `json:"update_progress"`

	ManagerPort int    `json:"manager_port"`
	BackendPort int    `json:"backend_port"`
	DataDir     string `json:"data_dir"`
	RuntimeDir  string `json:"runtime_dir"`
	ManagerLog  string `json:"manager_log"`
	UpdaterLog  string `json:"updater_log"`
	Arch        string `json:"arch"`
}

func releaseSummary(r *Release) *ReleaseSummary {
	if r == nil {
		return nil
	}
	return &ReleaseSummary{
		Version:     r.VersionText,
		Tag:         r.TagName,
		Name:        r.Name,
		Prerelease:  r.Prerelease || r.Version.IsPrerelease(),
		PublishedAt: r.PublishedAt,
		Notes:       r.Body,
		HTMLURL:     r.HTMLURL,
	}
}

func nowString() string {
	return time.Now().UTC().Format(time.RFC3339)
}
