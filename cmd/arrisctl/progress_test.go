package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"arris/internal/localpack"
)

// push --status：在跑、停着的任务多一行速率、预计剩余时间和短状态；传完的不显示。--json（和 MCP 的 upload_status）里是
// rate_bps、eta_seconds、chunk_size、note。
func TestPrintTaskProgress(t *testing.T) {
	task := &localpack.Task{ID: "t0123456789abcdef", SubmissionID: 5, State: localpack.TaskRunning, ChunkSize: 128 << 10,
		RateBPS: 39117, ETASeconds: 750, Note: "线路较慢，已改用 128 KiB 的片",
		Files: []localpack.TaskFile{{Path: "视频.mp4", Size: 44 << 20, Received: 12 << 20, State: localpack.FileUploading}}}
	var out bytes.Buffer
	printTask(&out, task)
	if want := "  38.2 KiB/s  预计剩余 12 分 30 秒  线路较慢，已改用 128 KiB 的片\n"; !strings.Contains(out.String(), want) {
		t.Fatalf("%s", out.String())
	}
	raw, _ := json.Marshal(task)
	for _, key := range []string{`"rate_bps":39117`, `"eta_seconds":750`, `"chunk_size":131072`, `"note":"线路较慢，已改用 128 KiB 的片"`} {
		if !strings.Contains(string(raw), key) {
			t.Fatalf("JSON 里没有 %s：%s", key, raw)
		}
	}
	task.State, task.ETASeconds, task.Note = localpack.TaskDone, 0, ""
	out.Reset()
	printTask(&out, task)
	if strings.Contains(out.String(), "KiB/s") {
		t.Fatalf("传完的不显示速率：%s", out.String())
	}
}
