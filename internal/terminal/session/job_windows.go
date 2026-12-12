//go:build windows

package session

// AssignHandle assigns an existing Windows process handle to the Job Object.
func (j *ProcessJob) AssignHandle(processHandle uintptr) error {
	return mapJobErr(j.job.AssignHandle(processHandle))
}
