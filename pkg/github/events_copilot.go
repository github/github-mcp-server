package github

import "time"

// The Copilot area covers the Copilot coding agent, Copilot code review and
// agent automations: tasks and their sessions, pull requests the agent opens,
// reviews, and automations being created, edited and deleted. Its events are
// polled from the REST endpoints the Copilot tools already call.
func init() {
	registerEventArea(eventArea{
		definitions: []eventDefinition{
			{contract: CopilotTaskUpdatedContract, reader: "get_copilot_task_status"},
			{contract: CopilotTaskCompletedContract, reader: "get_copilot_task_status"},
			{contract: CopilotTaskPullRequestOpenedContract, reader: "get_copilot_task_status"},
			{contract: CopilotSessionActivityContract, reader: "get_copilot_task_status"},
			{contract: CopilotSessionCompletedContract, reader: "get_copilot_task_status"},
			{contract: CopilotAutomationCreatedContract, reader: "list_automations"},
			{contract: CopilotAutomationChangedContract, reader: "get_automation"},
			// No tool reads an issue's timeline or a pull request's reviews as
			// such, so each event is gated by the read tool of the issue or
			// pull request it follows (the same reader the issue lifecycle
			// event uses). Both read data that lockdown mode restricts by
			// author, and the pollers cannot apply that filter, so lockdown
			// connections do not get them.
			{contract: CopilotIssuePullRequestOpenedContract, reader: "issue_read", withheldInLockdown: true},
			{contract: CopilotCodeReviewCompletedContract, reader: "pull_request_read", withheldInLockdown: true},
		},
		rest: restCopilotEventBackends,
	})
}

func restCopilotEventBackends(client eventsClientFunc) EventBackends {
	return buildCopilotEventBackends(client, copilotTaskReadTTL)
}

// buildCopilotEventBackends is restCopilotEventBackends with the time a task
// read is shared chosen by the caller.
func buildCopilotEventBackends(client eventsClientFunc, taskReadTTL time.Duration) EventBackends {
	getter := newConditionalGetter()
	tasks := &copilotTaskPollers{reader: newCopilotTaskReader(client, getter, taskReadTTL)}
	automations := &restCopilotAutomationPollers{client: client, http: getter}
	github := &restCopilotGitHubPollers{client: client, http: getter}
	return EventBackends{
		EventCopilotTaskUpdated:            {Poller: tasks.updated()},
		EventCopilotTaskCompleted:          {Poller: tasks.completed()},
		EventCopilotTaskPullRequestOpened:  {Poller: tasks.pullRequestOpened()},
		EventCopilotSessionActivity:        {Poller: tasks.sessionActivity()},
		EventCopilotSessionCompleted:       {Poller: tasks.sessionCompleted()},
		EventCopilotAutomationCreated:      {Poller: automations.created()},
		EventCopilotAutomationChanged:      {Poller: automations.changed()},
		EventCopilotIssuePullRequestOpened: {Poller: github.issuePullRequestOpened()},
		EventCopilotCodeReviewCompleted:    {Poller: github.codeReviewCompleted()},
	}
}
