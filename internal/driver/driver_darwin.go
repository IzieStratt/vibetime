package driver

import "os/exec"

func systemSnapshot() (Snapshot, error) {
	ps, err := exec.Command("ps", "-axo", "comm=").Output()
	if err != nil {
		return Snapshot{}, err
	}
	s := Snapshot{Processes: parsePs(string(ps))}
	if out, err := exec.Command("pmset", "-g", "assertions").Output(); err == nil {
		s.Assertions = parsePmset(string(out))
	}
	return s, nil
}
