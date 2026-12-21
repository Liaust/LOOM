package boards

import (
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"

	"loom.local/loom/internal/testpg"
)

func ptr[T any](v T) *T { return &v }

func TestBoardsPostgresJourney(t *testing.T) {
	db, _ := testpg.New(t)
	s := Service{DB: db}
	ctx := t.Context()
	agent := Actor{Principal: "fixture:agent", Label: "researcher"}
	require := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	code := func(err error, want string) *Error {
		t.Helper()
		var e *Error
		if !errors.As(err, &e) || e.Code != want {
			t.Fatalf("want %s, got %v", want, err)
		}
		return e
	}
	in := TaskInput{Title: ptr("Renew library card"), MutationRequest: MutationRequest{RequestID: "inbox-1"}}
	inboxTask, err := s.WriteTask(ctx, agent, "", in)
	require(err)
	replay, err := s.WriteTask(ctx, agent, "", in)
	require(err)
	if replay != inboxTask {
		t.Fatalf("replayed create=%+v want %+v", replay, inboxTask)
	}
	in.Title = ptr("Different title")
	_, err = s.WriteTask(ctx, agent, "", in)
	code(err, "work.request_conflict")
	inbox, err := s.Board(ctx, inboxTask.BoardID)
	require(err)
	if !inbox.Inbox || inbox.OpenCount != 1 {
		t.Fatalf("inbox=%+v", inbox)
	}

	stage := &Field{Type: "choice", Options: []string{"waiting", "shortlist"}}
	home, err := s.WriteBoard(ctx, agent, "", BoardInput{Title: ptr("Supplier comparison"), Tags: ptr([]string{"purchasing"}), Fields: map[string]*Field{"stage": stage}})
	require(err)
	dest, err := s.WriteBoard(ctx, agent, "", BoardInput{Title: ptr("Supplier comparison archive")})
	require(err)
	references, err := s.WriteBoard(ctx, agent, "", BoardInput{Title: ptr("Related work")})
	require(err)
	list, err := s.ListBoards(ctx, BoardFilter{Tag: "purchasing", Text: "comparison"})
	require(err)
	if len(list.Items) != 1 || list.Items[0].ID != home.ID {
		t.Fatalf("unexpected board list %+v", list)
	}
	values := map[string]json.RawMessage{"stage": json.RawMessage(`"waiting"`)}
	task, err := s.WriteTask(ctx, agent, "", TaskInput{Title: ptr("Compare 20%_ delivery times"), BoardID: home.ID, Values: values})
	require(err)
	_, err = s.WriteTask(ctx, agent, task.ID, TaskInput{MutationRequest: MutationRequest{IfVersion: task.Version}, Values: map[string]json.RawMessage{"stage": json.RawMessage(`"wrong"`)}})
	if actual := code(err, "work.invalid_field"); len(actual.Choices) != 2 {
		t.Fatalf("missing choices: %+v", actual)
	}
	_, err = s.WriteBoard(ctx, agent, home.ID, BoardInput{MutationRequest: MutationRequest{IfVersion: home.Version}, Fields: map[string]*Field{"stage": nil}})
	if actual := code(err, "work.field_in_use"); actual.Count != 1 || actual.Examples[0] != task.ID {
		t.Fatalf("missing affected task: %+v", actual)
	}
	_, err = s.WriteTask(ctx, agent, task.ID, TaskInput{BoardID: dest.ID, MutationRequest: MutationRequest{IfVersion: task.Version}})
	code(err, "work.incompatible_move")
	unchanged, err := s.Task(ctx, task.ID, "")
	require(err)
	if unchanged.BoardID != home.ID || string(unchanged.Values["stage"]) != `"waiting"` {
		t.Fatalf("rejected move changed task %+v", unchanged)
	}
	byField, err := s.ListTasks(ctx, TaskFilter{BoardID: home.ID, Where: "stage=waiting", Text: "%_"})
	require(err)
	if len(byField.Items) != 1 || byField.Items[0].ID != task.ID {
		t.Fatalf("unexpected filtered list %+v", byField)
	}
	_, err = s.AddLink(ctx, agent, references.ID, LinkInput{TaskID: task.ID})
	require(err)
	_, err = s.AddLink(ctx, agent, dest.ID, LinkInput{TaskID: task.ID})
	require(err)
	_, err = s.WriteBoard(ctx, agent, dest.ID, BoardInput{MutationRequest: MutationRequest{IfVersion: dest.Version}, Fields: map[string]*Field{"stage": stage}})
	require(err)
	task, err = s.WriteTask(ctx, agent, task.ID, TaskInput{BoardID: dest.ID, MutationRequest: MutationRequest{IfVersion: task.Version}})
	require(err)
	refList, err := s.ListTasks(ctx, TaskFilter{BoardID: references.ID, IncludeRefs: true})
	require(err)
	if len(refList.Items) != 1 || refList.Items[0].ID != task.ID || refList.Items[0].BoardID != dest.ID || !refList.Items[0].Referenced {
		t.Fatalf("moved reference=%+v", refList)
	}
	changed, err := s.Task(ctx, task.ID, "")
	require(err)
	if len(changed.Backlinks) != 1 || changed.Backlinks[0].SourceBoard != references.ID {
		t.Fatalf("redundant link survived move: %+v", changed.Backlinks)
	}
	global, err := s.ListTasks(ctx, TaskFilter{Text: "delivery"})
	require(err)
	if len(global.Items) != 1 {
		t.Fatalf("global duplicated a referenced task: %+v", global)
	}

	var wg sync.WaitGroup
	results := make(chan error, 2)
	for _, title := range []string{"Delivery check A", "Delivery check B"} {
		wg.Go(func() {
			_, err := s.WriteTask(ctx, agent, task.ID, TaskInput{Title: ptr(title), MutationRequest: MutationRequest{IfVersion: task.Version}})
			results <- err
		})
	}
	wg.Wait()
	close(results)
	successes := 0
	for err := range results {
		if err == nil {
			successes++
		} else if c := code(err, "work.conflict"); c.CurrentVersion != task.Version+1 {
			t.Fatalf("conflict missing current version %+v", c)
		}
	}
	if successes != 1 {
		t.Fatalf("concurrent successes=%d", successes)
	}

	question, err := s.AddNote(ctx, agent, task.ID, NoteInput{Kind: "question", Needs: "operator", Text: "Is Friday essential?"})
	require(err)
	_, err = s.WriteTask(ctx, agent, task.ID, TaskInput{Status: "done"})
	require(err)
	waiting, err := s.ListTasks(ctx, TaskFilter{Needs: "operator"})
	require(err)
	if len(waiting.Items) != 1 || waiting.Items[0].Status != "done" {
		t.Fatalf("needs failed to include a done task %+v", waiting)
	}
	answer := NoteInput{Kind: "answer", QuestionID: question.ID, Text: "Yes", MutationRequest: MutationRequest{RequestID: "answer-1"}}
	first, err := s.AddNote(ctx, agent, task.ID, answer)
	require(err)
	second, err := s.AddNote(ctx, agent, task.ID, answer)
	require(err)
	if first != second {
		t.Fatalf("answer replay=%+v, want %+v", second, first)
	}
	active, err := s.AddNote(ctx, agent, task.ID, NoteInput{Kind: "question", Needs: "operator", Text: "Which Friday?"})
	require(err)
	answer.RequestID = "stale-answer"
	_, err = s.AddNote(ctx, agent, task.ID, answer)
	if failure := code(err, "work.question_conflict"); failure.QuestionID != active.ID {
		t.Fatalf("question conflict=%+v", failure)
	}
	changed, err = s.Task(ctx, task.ID, "")
	require(err)
	if len(changed.Notes) != 3 || changed.Question == nil || changed.Question.ID != active.ID || changed.Status != "done" {
		t.Fatalf("history or state changed %+v", changed)
	}

	referenceBoard, err := s.Board(ctx, references.ID)
	require(err)
	if referenceBoard.OpenCount != 0 || referenceBoard.DoneCount != 0 || len(referenceBoard.Links) != 1 || referenceBoard.Links[0].TaskStatus != "done" {
		t.Fatalf("referenced completion affected owned counts: %+v", referenceBoard)
	}
	_, err = s.RemoveLink(ctx, agent, references.ID, referenceBoard.Links[0].ID, MutationRequest{})
	require(err)
	_, err = s.Task(ctx, task.ID, "")
	require(err)
	homeAfterMove, err := s.Board(ctx, dest.ID)
	require(err)
	filed, err := s.WriteBoard(ctx, agent, dest.ID, BoardInput{Filed: ptr(true), MutationRequest: MutationRequest{IfVersion: homeAfterMove.Version}})
	require(err)
	ordinaryDone, err := s.ListTasks(ctx, TaskFilter{Status: "done", Text: "delivery"})
	require(err)
	if len(ordinaryDone.Items) != 0 {
		t.Fatalf("ordinary Done included filed work: %+v", ordinaryDone)
	}
	filedDone, err := s.ListTasks(ctx, TaskFilter{BoardID: filed.ID, Status: "done", Text: "delivery"})
	require(err)
	if len(filedDone.Items) != 1 || filedDone.Items[0].ID != task.ID {
		t.Fatalf("explicit history lost the filed task: %+v", filedDone)
	}
	_, err = s.WriteTask(ctx, agent, task.ID, TaskInput{Status: "open"})
	code(err, "work.board_filed")
	_, err = s.WriteTask(ctx, agent, "", TaskInput{Title: ptr("Late addition"), BoardID: dest.ID})
	code(err, "work.board_filed")
	_, err = s.WriteBoard(ctx, agent, dest.ID, BoardInput{Filed: ptr(false), MutationRequest: MutationRequest{IfVersion: filed.Version}})
	require(err)
	_, err = s.WriteTask(ctx, agent, task.ID, TaskInput{Status: "open"})
	require(err)

	// A representative dataset checks keyset ordering and uniqueness without
	// generating an extra standalone test harness.
	if _, err := db.ExecContext(ctx, `INSERT INTO boards.tasks(board_id,title,due_date)
		SELECT $1,'Paging ' || n, CASE WHEN n % 2 = 0 THEN date '2027-01-01' END FROM generate_series(1,500) n`,
		mustFixtureBoardID(t, dest.ID)); err != nil {
		t.Fatal(err)
	}
	filter := TaskFilter{Text: "Paging"}
	seen := map[string]bool{}
	for {
		page, err := s.ListTasks(ctx, filter)
		require(err)
		for _, row := range page.Items {
			if seen[row.ID] {
				t.Fatalf("duplicate task %s", row.ID)
			}
			seen[row.ID] = true
		}
		if page.NextCursor == "" {
			break
		}
		filter.Cursor = page.NextCursor
	}
	if len(seen) != 500 {
		t.Fatalf("paged %d tasks", len(seen))
	}
}

func mustFixtureBoardID(t *testing.T, id string) int64 {
	t.Helper()
	var n int64
	if _, err := fmt.Sscanf(id, "B%d", &n); err != nil {
		t.Fatal(err)
	}
	return n
}
