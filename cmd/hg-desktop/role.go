package main

// buildRole is set by the desktop packaging script. A source build defaults
// to Worker and does not accept a role at runtime.
var buildRole = "worker"

type appRole string

const (
	workerRole      appRole = "worker"
	coordinatorRole appRole = "coordinator"
)

func (role appRole) label() string {
	if role == coordinatorRole {
		return "Coordinator"
	}
	return "Worker"
}

func (role appRole) name() string {
	return "Hybrid-Grid " + role.label()
}
