package deploy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/lucataco/cloudex/go/internal/cloudflare"
)

type UndeployOptions struct {
	Token                   string
	AccountID               string
	PreviewDomain           string
	RememberedPreviewDomain string
	ExistingURL             string
	ExistingKey             string
	ExistingAccountID       string
	// Confirm is asked before deleting resources in the account. Nil means no.
	Confirm func(question string) bool
	Log     io.Writer
}

type UndeployResult struct {
	AccountID           string `json:"accountId"`
	APIURL              string `json:"apiUrl,omitempty"`
	PreviewZone         string `json:"previewZone,omitempty"`
	WorkerDeleted       bool   `json:"workerDeleted"`
	ContainerAppDeleted bool   `json:"containerAppDeleted"`
	DatabaseDeleted     bool   `json:"databaseDeleted"`
	BucketDeleted       bool   `json:"bucketDeleted"`
	BucketNotEmpty      bool   `json:"bucketNotEmpty,omitempty"`
}

// Undeploy removes the Cloudflare resources cloudex deploy created: the
// preview route and wildcard DNS record, the API Worker, its container
// application, the D1 database and the R2 bucket (when empty).
func Undeploy(ctx context.Context, o UndeployOptions) (*UndeployResult, error) {
	if o.Log == nil {
		o.Log = io.Discard
	}
	log := func(format string, args ...any) { fmt.Fprintf(o.Log, "  "+format+"\n", args...) }
	cf := cloudflare.New(o.Token)

	account, err := pickAccount(ctx, cf, o.AccountID)
	if err != nil {
		return nil, err
	}
	log("Account %s (%s)", account.Name, account.ID)

	apiURL := ""
	if sub, err := cf.WorkersSubdomain(ctx, account.ID); err == nil && sub != "" {
		apiURL = fmt.Sprintf("https://%s.%s.workers.dev", WorkerName, sub)
	}

	zone := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(o.PreviewDomain)), ".")
	if zone == "" && apiURL != "" {
		ours := o.ExistingURL == apiURL || (o.ExistingAccountID == account.ID && isWorkersDevAPI(o.ExistingURL))
		if live, err := inspect(ctx, apiURL, o.ExistingKey, ours); err == nil && live.previewZone != "" {
			zone = live.previewZone
		}
	}
	if zone == "" && o.ExistingAccountID == account.ID {
		zone = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(o.RememberedPreviewDomain)), ".")
	}

	var items []string
	items = append(items, fmt.Sprintf("Worker %s (and its Durable Objects, sandboxes and provider keys)", WorkerName))
	items = append(items, fmt.Sprintf("container application %s", containerName))
	items = append(items, fmt.Sprintf("D1 database %s", DatabaseName))
	items = append(items, fmt.Sprintf("R2 bucket %s (if empty)", BucketName))
	if zone != "" {
		items = append(items, fmt.Sprintf("preview route *.%s/* and Cloudex's *.%s DNS record", zone, zone))
	}
	question := fmt.Sprintf("Remove Cloudex from account %s (%s)?\nThis deletes:\n  - %s\nThis can't be undone.",
		account.Name, account.ID, strings.Join(items, "\n  - "))
	if o.Confirm == nil || !o.Confirm(question) {
		return nil, errors.New("not removed; pass --yes to confirm without a prompt")
	}

	res := &UndeployResult{AccountID: account.ID, APIURL: apiURL, PreviewZone: zone}

	if zone != "" {
		if err := retirePreviews(ctx, cf, account.ID, zone, log); err != nil {
			return res, err
		}
	}

	nsID, err := cf.DurableObjectNamespace(ctx, account.ID, WorkerName, "Sandbox")
	if err != nil {
		var cfErr *cloudflare.Error
		if !errors.As(err, &cfErr) || cfErr.Status != http.StatusNotFound {
			nsID = ""
		}
	}

	deleted, err := cf.DeleteWorker(ctx, account.ID, WorkerName)
	if err != nil {
		return res, stepError("deleting Worker "+WorkerName, permScripts, err)
	}
	res.WorkerDeleted = deleted
	if deleted {
		log("Deleted Worker %s", WorkerName)
	} else {
		log("Worker %s was already gone", WorkerName)
	}

	deleted, err = cf.DeleteContainerApplication(ctx, account.ID, containerName, nsID)
	if err != nil {
		var cfErr *cloudflare.Error
		if errors.As(err, &cfErr) && cfErr.Status == http.StatusUnauthorized && cfErr.Code == 1000 {
			log("Skipped container application %s (Containers are not enabled on this account)", containerName)
		} else {
			return res, stepError("deleting container application "+containerName, permContainers, err)
		}
	} else {
		res.ContainerAppDeleted = deleted
		if deleted {
			log("Deleted container application %s", containerName)
		} else {
			log("Container application %s was already gone", containerName)
		}
	}

	deleted, err = cf.DeleteD1(ctx, account.ID, DatabaseName)
	if err != nil {
		return res, stepError("deleting D1 database "+DatabaseName, permD1, err)
	}
	res.DatabaseDeleted = deleted
	if deleted {
		log("Deleted D1 database %s", DatabaseName)
	} else {
		log("D1 database %s was already gone", DatabaseName)
	}

	deleted, err = cf.DeleteR2Bucket(ctx, account.ID, BucketName)
	if err != nil {
		var cfErr *cloudflare.Error
		switch {
		case errors.As(err, &cfErr) && cfErr.Status == http.StatusConflict:
			res.BucketNotEmpty = true
			log("R2 bucket %s still holds backups or named saves; empty and delete it in the Cloudflare dashboard", BucketName)
		case errors.As(err, &cfErr) && cfErr.Code == 10042:
			log("Skipped R2 bucket %s (R2 is not enabled on this account)", BucketName)
		case denied(err):
			log("Left R2 bucket %s alone: token lacks R2 permission", BucketName)
		default:
			return res, fmt.Errorf("deleting R2 bucket %s: %w", BucketName, err)
		}
	} else {
		res.BucketDeleted = deleted
		if deleted {
			log("Deleted R2 bucket %s", BucketName)
		} else {
			log("R2 bucket %s was already gone", BucketName)
		}
	}

	return res, nil
}
