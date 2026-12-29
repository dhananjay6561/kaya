package tools

import "github.com/dhananjay6561/kaya/core/internal/agent"

var (
	clockGroup = agent.Group{
		Name: "clock", Can: "tell the time in other cities",
		Use: "the time in another city or time zone, or turning a time from one zone into another",
	}
	tasksGroup = agent.Group{
		Name: "tasks", Can: "keep track of what they have to get done",
		Use: "what is pending, due or left for them to do; something they have to do, send, submit or have ready by some time. A message that says what is needed and by when (\"by Friday\", \"kal raat tak\") is that: they have to get it done, they are not asking you to find it, so search is false; news on such a task: part of it done, all of it done, a new deadline, or to drop it",
	}
	watchGroup = agent.Group{
		Name: "watch", Can: "watch for a mail or message they expect and tell them when it comes",
		Use: "telling them when a mail or a reply they expect comes, no longer watching for one, or going on after they say what came is not it",
	}
	remindersGroup = agent.Group{
		Name: "reminders", Can: "set, list and cancel reminders and scheduled messages",
		Use: "setting, changing, listing or stopping a reminder, or anything to be done or sent later or again and again",
	}
	webGroup = agent.Group{
		Name: "web", Can: "search the web and open links",
		Use: "looking something up on the internet, or opening a link",
	}
	documentsGroup = agent.Group{
		Name: "documents", Can: "read PDFs, photos and documents they got",
		Use: "what a PDF, photo, ticket, card, bill, letter or other document they were sent says",
	}
	googleGroup = agent.Group{
		Name: "google", Can: "connect or disconnect a Google account",
		Use: "connecting, reconnecting, disconnecting or checking a Google account",
	}
	calendarGroup = agent.Group{
		Name: "calendar", Can: "read their calendar and add events",
		Use: "their plans, meetings, events or free time, or adding an event",
	}
	mailGroup = agent.Group{
		Name: "mail", Can: "search, read and send mail",
		Use: "finding, reading, answering or sending email, or a file that came by email",
	}
	sheetsGroup = agent.Group{
		Name: "sheets", Can: "read and update their Google Sheets",
		Use: "reading, counting, adding or changing rows in a spreadsheet, sheet or tracker they already have",
	}
	sheetDesignGroup = agent.Group{
		Name: "sheet_design", Can: "make new sheets, charts, summaries and tables",
		Use: "making a new spreadsheet or sheet that does not exist yet, or a chart, summary tab or formatting in one",
	}
	driveGroup = agent.Group{
		Name: "drive", Can: "save files to Google Drive and share them",
		Use: "saving or uploading a file to Google Drive, the files put there, or a link to share one",
	}
	logGroup = agent.Group{
		Name: "log", Can: "tell what you did for them and when",
		Use: "whether you, the assistant, did, sent, added, set or changed something for them, or what all you have done; never what someone else did",
	}
	messagesGroup = agent.Group{
		Name: "messages", Can: "send a WhatsApp message to someone",
		Use: "sending or forwarding a WhatsApp message to a person or group",
	}
)

// googleGroups are the groups whose tools may need a Google account, so connecting one is offered
// with each of them.
var googleGroups = []agent.Group{googleGroup, calendarGroup, mailGroup, documentsGroup, sheetsGroup, sheetDesignGroup, driveGroup}
