package github

import (
	"encoding/json"
	"slices"

	"github.com/github/github-mcp-server/v2/pkg/events"
	"github.com/github/github-mcp-server/v2/pkg/webhookforward"
)

func init() {
	registerEventForwarding(forwardedArea{
		webhooks: []string{"label"},
		targets: map[string]forwardedTarget{
			EventLabelLifecycleChange: func(sub events.Subscription) (string, string, string, bool) {
				args, ok := sub.Arguments.(LabelLifecycleChangedArgs)
				return args.Owner, args.Repo, forwardedRepositoryLabels, ok
			},
		},
		subjects: labelDeliverySubjects,
	})
}

// forwardedRepositoryLabels is the subject of a subscription to the labels of a
// repository.
const forwardedRepositoryLabels = "labels"

var labelWebhookActions = []string{"created", "edited", "deleted"}

// labelDeliverySubjects names the labels of the repository a label delivery
// concerns. Other deliveries name nothing, so they never cause a read.
func labelDeliverySubjects(d webhookforward.Delivery) []string {
	if d.Event != "label" {
		return nil
	}
	var payload struct {
		Action string `json:"action"`
	}
	if json.Unmarshal(d.Body, &payload) != nil || !slices.Contains(labelWebhookActions, payload.Action) {
		return nil
	}
	return []string{forwardedRepositoryLabels}
}
