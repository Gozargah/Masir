package main

import (
	"encoding/json"
	"fmt"

	"github.com/Gozargah/Masir/libs/masir-core/doctor"
)

// cmdDoctor gathers what the daemon reports, then runs the read-only checks.
// Nothing here changes state: every problem comes back as a suggested command.
func cmdDoctor(a args) error {
	verbose := a.boolean("all", false) || a.boolean("verbose", false)
	var reports []doctor.Report

	if a.boolean("json", false) {
		env := gatherDoctorEnv()
		reports = doctor.Run(appCtx, env)
		type row struct {
			ID     string `json:"id"`
			Title  string `json:"title"`
			Group  string `json:"group"`
			State  string `json:"state"`
			Detail string `json:"detail"`
			Fix    string `json:"fix,omitempty"`
		}
		rows := make([]row, 0, len(reports))
		for _, r := range reports {
			rows = append(rows, row{r.ID, r.Title, r.Group, r.State.String(), r.Detail, r.Fix})
		}
		out := map[string]any{"version": version, "worst": doctor.Worst(reports).String(), "checks": rows}
		b, _ := json.MarshalIndent(out, "", "  ")
		fmt.Println(string(b))
		return doctorExit(reports)
	}

	label := "v" + version
	if version == "" || version == "dev" {
		label = "dev build"
	}
	checks := doctor.Checks()
	view := newDoctorView(label, checks)
	env := gatherDoctorEnv()
	reports = doctor.RunChecks(appCtx, checks, env, func(i int, r doctor.Result) {
		view.record(i, r, verbose)
	})
	view.live.Stop()
	printDoctorFixes(reports)
	printDoctorSummary(reports, verbose)
	return doctorExit(reports)
}

// gatherDoctorEnv reads what the running daemon knows, without starting one.
func gatherDoctorEnv() doctor.Env {
	return doctor.Gather(appCtx, doctor.Source{
		Client:  doctor.CLI,
		Version: version,
		Daemon:  runningDaemon,
		Timeout: statusTimeout,
	})
}

// doctorExit turns the worst result into the command's exit code: 2 for a
// problem, 1 for a warning, 0 when everything that ran passed.
func doctorExit(reports []doctor.Report) error {
	switch doctor.Worst(reports) {
	case doctor.Fail:
		exitStatus = 2
	case doctor.Warn:
		exitStatus = 1
	}
	return nil
}
