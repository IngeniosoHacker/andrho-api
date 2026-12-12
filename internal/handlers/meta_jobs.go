package handlers

import (
	"context"
	"log"

	"github.com/IngeniosoHacker/andrho-api/internal/db"
	"github.com/IngeniosoHacker/andrho-api/internal/provision"
)

// moveMetaJobsToOwner: once AndRho's Meta app is live, the signup's meta
// jobs that waited for Meta now wait for the owner to connect the Page,
// but only on accounts whose plan (or add-ons) includes Facebook e
// Instagram: elsewhere the section is locked and the job would never end.
// Returns how many moved.
func (h *Handler) moveMetaJobsToOwner(ctx context.Context) int {
	jobs, err := db.JobsWaiting(ctx, h.Accounts, []string{provision.StatusWaitingMeta})
	if err != nil {
		log.Printf("meta: waiting jobs: %v", err)
		return 0
	}
	n := 0
	for _, j := range jobs {
		if j.Kind != "meta" {
			continue
		}
		caps, err := h.accountCaps(ctx, j.AccountID)
		if err != nil || !caps.Social {
			continue
		}
		if err := db.UpdateProvisioningJob(ctx, h.Accounts, j.ID, provision.StatusWaitingClient, provision.MetaConnectDetail, nil, false); err != nil {
			log.Printf("meta: move job %s: %v", j.ID, err)
			continue
		}
		n++
	}
	return n
}
