// SPDX-License-Identifier: GPL-3.0-only
package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"strings"
)

// Only read operations may run off the editor thread. A child process keeps
// signal handling and stdout capture separate from the terminal session.
func workspaceRead(command string) bool {
	switch command {
	case "status", "test", "doctor", "scan":
		return true
	}
	return false
}

type workspaceRequest struct {
	Args           []string
	Chinese, Color bool
}

func (a *app) workspaceWorker() error {
	var req workspaceRequest
	if json.NewDecoder(io.LimitReader(os.Stdin, 1<<20)).Decode(&req) != nil || len(req.Args) == 0 || !workspaceRead(req.Args[0]) {
		return errUsage
	}
	a.zh = req.Chinese
	workspaceColor = req.Color
	// Do not feed slash command operands through target or agent parsing.
	return a.runLocal(req.Args)
}

type workspaceJob struct {
	cmd         *exec.Cmd
	done        chan error
	output      bytes.Buffer
	interrupted bool
}

// Continue draining even once the transcript budget is exhausted.
func (j *workspaceJob) Write(p []byte) (int, error) {
	n := len(p)
	if left := (1 << 20) - j.output.Len(); left > 0 {
		if len(p) > left {
			p = p[:left]
		}
		j.output.Write(p)
	}
	return n, nil
}

func (v *workspaceView) startJob(args []string) error {
	exe, e := os.Executable()
	if e != nil {
		return e
	}
	input, e := json.Marshal(workspaceRequest{args, v.app.zh, colors()})
	if e != nil {
		return e
	}
	j := &workspaceJob{cmd: exec.Command(exe, "--workspace-read"), done: make(chan error, 1)}
	j.cmd.Stdin = bytes.NewReader(input)
	j.cmd.Stdout, j.cmd.Stderr = j, j
	if e = j.cmd.Start(); e != nil {
		return e
	}
	v.job = j
	go func() { j.done <- j.cmd.Wait() }()
	return nil
}
func (j *workspaceJob) interrupt() {
	if !j.interrupted {
		if err := j.cmd.Process.Signal(os.Interrupt); err == nil {
			j.interrupted = true
		}
	}
}
func (v *workspaceView) stopJob() {
	if j := v.job; j != nil {
		j.interrupt()
		<-j.done
		v.job = nil
	}
}
func (v *workspaceView) collectJob() bool {
	j := v.job
	if j == nil {
		return false
	}
	select {
	case err := <-j.done:
		v.job = nil
		text := strings.Trim(j.output.String(), "\r\n")
		switch {
		case j.interrupted && err != nil:
			v.add(v.app.tr("Interrupted", "已中断"), warning)
		case err != nil:
			if text == "" {
				text = err.Error()
			}
			v.add(text, failure)
		case text != "":
			v.add(text, "")
		}
		return true
	default:
		return false
	}
}
