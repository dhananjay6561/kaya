//go:build live || evals

package chat

import (
	"testing"
	"time"

	"github.com/dhananjay6561/kaya/core/internal/agent"
	"github.com/dhananjay6561/kaya/core/internal/tools"
)

// everyTool is every tool Kaya has, for planning and counting only: none of them can run but the
// ones given, which take the place of their namesakes.
func everyTool(t *testing.T, ist *time.Location, real ...agent.Tool) *agent.Registry {
	t.Helper()
	all := []agent.Tool{
		tools.Clock(ist, time.Now), tools.OpenTasks(nil, nil, nil, ist, time.Now), tools.AddTask(nil, nil, ist, time.Now), tools.UpdateTask(nil, nil, ist, time.Now), tools.SetReminder(nil, ist, time.Now), tools.ListReminders(nil, ist, time.Now),
		tools.CancelReminder(nil, ist, time.Now), tools.MoveReminder(nil, ist, time.Now), tools.RemindAgain(nil, ist, time.Now), tools.WebSearch(nil, nil, ist, nil), tools.ReadPage(nil, nil, nil), tools.FindDocuments(nil, ist),
		tools.ReadDocument(nil, ist), tools.GoogleAccount(nil, ist, nil), tools.GoogleDisconnect(nil, nil), tools.CalendarEvents(nil, nil, ist, time.Now),
		tools.CalendarAdd(nil, nil, ist, time.Now), tools.MailSearch(nil, nil, ist), tools.MailRead(nil, nil, ist), tools.MailAttachment(nil, nil, nil, nil, ist, nil),
		tools.MailSend(nil, nil, nil), tools.SheetsFind(nil, nil, ist), tools.SheetRead(nil, nil), tools.SheetUpdate(nil, nil, nil), tools.SheetAddRow(nil, nil, nil),
		tools.SheetCreate(nil, nil), tools.SheetStyle(nil, nil, nil), tools.SheetSummary(nil, nil, nil), tools.SheetChart(nil, nil, nil),
		tools.WaitFor(nil, nil, nil, ist, time.Now), tools.StopWaiting(nil), tools.ActionLog(nil, ist, time.Now),
		tools.DriveUpload(nil, nil, nil, ist), tools.DriveFiles(nil, nil, ist), tools.DriveShare(nil, nil, nil, ist), tools.SendMessage(nil, nil),
	}
	for i := range all {
		for _, tool := range real {
			if all[i].Name == tool.Name {
				all[i] = tool
			}
		}
	}
	r, err := agent.NewRegistry(all...)
	if err != nil {
		t.Fatal(err)
	}
	return r
}
