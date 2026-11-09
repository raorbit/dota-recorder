package procs

import (
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Job is a Windows Job Object set to kill its processes when its last handle closes. Holding it for
// the life of the app means OBS dies with this process even on a hard crash, where no cleanup runs.
// A surviving OBS would keep the websocket port and a capture lock and block the next launch.
type Job struct {
	handle windows.Handle
}

// NewJob creates the Job Object.
func NewJob() (*Job, error) {
	handle, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, fmt.Errorf("create the job object: %w", err)
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	_, err = windows.SetInformationJobObject(handle, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)))
	if err != nil {
		windows.CloseHandle(handle)
		return nil, fmt.Errorf("set the job's kill-on-close limit: %w", err)
	}
	return &Job{handle: handle}, nil
}

// Assign puts a process in the job. Children it starts afterward join automatically.
func (j *Job) Assign(pid int) error {
	process, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		return fmt.Errorf("open process %d: %w", pid, err)
	}
	defer windows.CloseHandle(process)
	if err := windows.AssignProcessToJobObject(j.handle, process); err != nil {
		return fmt.Errorf("assign process %d to the job: %w", pid, err)
	}
	return nil
}

// Close releases the job, which ends every process in it.
func (j *Job) Close() error {
	return windows.CloseHandle(j.handle)
}
