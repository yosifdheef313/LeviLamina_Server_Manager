//go:build !windows

package process

import "syscall"

// processJob wraps a Unix process group so terminating the manager stops the
// entire server subtree (including Wine helper processes) cleanly.
type processJob struct {
	pgid int
}

func newKillOnCloseJob() (*processJob, error) {
	return &processJob{}, nil
}

func (j *processJob) AssignPID(pid int) error {
	if j == nil || pid <= 0 {
		return nil
	}
	j.pgid = pid
	return nil
}

func (j *processJob) Terminate(_ uint32) error {
	if j == nil || j.pgid <= 0 {
		return nil
	}
	_ = syscall.Kill(-j.pgid, syscall.SIGKILL)
	return nil
}

func (j *processJob) Close() error {
	if j == nil {
		return nil
	}
	j.pgid = 0
	return nil
}
