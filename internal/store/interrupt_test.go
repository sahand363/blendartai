package store

import (
	"testing"
)

func TestMarkInterrupted(t *testing.T) {
	s, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.CreateRun("r1")
	s.WriteRunState("r1", RunState{RunID: "r1", Status: "running"})
	s.PairDir("r1", 1, "a.png", "b.png")
	s.WriteStep("r1", StepRecord{Step: 1, Dir: StepDirName(1, "a.png", "b.png"), Status: "drawing"})
	s.CreateRun("r2")
	s.WriteRunState("r2", RunState{RunID: "r2", Status: "stopped", StopReason: "target_reached"})
	if n := s.MarkInterrupted(); n != 1 {
		t.Fatalf("closed %d runs", n)
	}
	runs, _ := s.ListRuns()
	for _, r := range runs {
		if r.State.Status != "stopped" {
			t.Fatalf("%s still %s", r.RunID, r.State.Status)
		}
		if r.RunID == "r2" && r.State.StopReason != "target_reached" {
			t.Fatal("finished run was changed")
		}
	}
	steps, _ := s.ListSteps("r1")
	if steps[0].Status != "failed" {
		t.Fatalf("step %s", steps[0].Status)
	}
}
