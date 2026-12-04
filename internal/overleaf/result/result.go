// Package result names the answers of the cleanup API of the Ayakaleaf fork (module cleanup-api, 6.3.4-dhbw.7 or later), shared by its client (package overleaf) and the cleanup (package accounts).
package result

const (
	Deleted      = "deleted"
	NotFound     = "not_found"
	Active       = "active"
	Admin        = "admin"
	OwnsProjects = "owns_projects"
)
