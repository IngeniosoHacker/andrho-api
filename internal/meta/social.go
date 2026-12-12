package meta

// Facebook and Instagram as the business's channel (beyond the live
// sales): posts on the Page (now or scheduled, one photo or several),
// Instagram posts (one image or a carousel), the product catalog synced
// from the ERP, and the engagement of the Page's recent posts.
//
// Permissions (README, "Meta: auditoría de permisos"): Page posts use
// pages_manage_posts (already asked for the live sales); Instagram needs
// instagram_basic + instagram_content_publish; the catalog needs
// catalog_management (with business_management). Engagement counts come
// from pages_read_engagement, so no read_insights is needed.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Photo is an image to upload to the Page.
type Photo struct {
	Data     []byte
	Filename string
}

// Scheduling limits for Page posts: Meta takes 10 minutes to 30 days
// ahead (the docs say up to 75 days in one place; 30 is safe).
const (
	MinScheduleAhead = 10 * time.Minute
	MaxScheduleAhead = 30 * 24 * time.Hour
)

// ErrScheduleWindow: the time is too soon or too far for Meta.
var ErrScheduleWindow = errors.New("meta: a scheduled post must be 10 minutes to 30 days ahead")

// uploadUnpublished uploads one photo without posting it, to attach it to
// a feed post. temporary marks it for a scheduled post.
func (c *Client) uploadUnpublished(ctx context.Context, pageID, pageToken string, p Photo, temporary bool) (string, error) {
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	_ = w.WriteField("published", "false")
	if temporary {
		_ = w.WriteField("temporary", "true")
	}
	fw, err := w.CreateFormFile("source", p.Filename)
	if err != nil {
		return "", err
	}
	if _, err := fw.Write(p.Data); err != nil {
		return "", err
	}
	if err := w.Close(); err != nil {
		return "", err
	}
	var res struct {
		ID string `json:"id"`
	}
	if err := c.do(ctx, http.MethodPost, pageID+"/photos", url.Values{"access_token": {pageToken}}, &buf, w.FormDataContentType(), &res); err != nil {
		return "", err
	}
	return res.ID, nil
}

// PagePost publishes message with photos on the Page, or schedules it when
// at is not zero. One photo or several (Meta shows them as a gallery). It
// returns the post id.
func (c *Client) PagePost(ctx context.Context, pageID, pageToken, message string, photos []Photo, at time.Time) (string, error) {
	scheduled := !at.IsZero()
	if scheduled {
		ahead := time.Until(at)
		if ahead < MinScheduleAhead || ahead > MaxScheduleAhead {
			return "", ErrScheduleWindow
		}
	}
	if len(photos) == 1 && !scheduled {
		return c.PostPhoto(ctx, pageID, pageToken, photos[0].Data, photos[0].Filename, message)
	}
	payload := map[string]any{"message": message}
	media := []map[string]string{}
	for _, p := range photos {
		id, err := c.uploadUnpublished(ctx, pageID, pageToken, p, scheduled)
		if err != nil {
			return "", err
		}
		media = append(media, map[string]string{"media_fbid": id})
	}
	if len(media) > 0 {
		payload["attached_media"] = media
	}
	if scheduled {
		payload["published"] = false
		payload["scheduled_publish_time"] = at.Unix()
		payload["unpublished_content_type"] = "SCHEDULED"
	}
	var res struct {
		ID string `json:"id"`
	}
	if err := c.postJSON(ctx, pageID+"/feed", pageToken, payload, &res); err != nil {
		return "", err
	}
	return res.ID, nil
}

// IGMaxCarousel is how many images an Instagram carousel takes.
const IGMaxCarousel = 10

// IGPublish posts on the Instagram professional account linked to the
// Page: one image, or a carousel of up to 10. Instagram downloads the
// images, so imageURLs must be public (AndRho serves signed links). The
// API can't schedule: AndRho publishes scheduled ones itself when due.
func (c *Client) IGPublish(ctx context.Context, igUserID, pageToken, caption string, imageURLs []string) (string, error) {
	if len(imageURLs) == 0 {
		return "", errors.New("meta: instagram needs at least one image")
	}
	if len(imageURLs) > IGMaxCarousel {
		imageURLs = imageURLs[:IGMaxCarousel]
	}
	container := func(q url.Values) (string, error) {
		q.Set("access_token", pageToken)
		var res struct {
			ID string `json:"id"`
		}
		err := c.do(ctx, http.MethodPost, igUserID+"/media", q, nil, "", &res)
		return res.ID, err
	}
	var creation string
	if len(imageURLs) == 1 {
		id, err := container(url.Values{"image_url": {imageURLs[0]}, "caption": {caption}})
		if err != nil {
			return "", err
		}
		creation = id
	} else {
		children := []string{}
		for _, u := range imageURLs {
			id, err := container(url.Values{"image_url": {u}, "is_carousel_item": {"true"}})
			if err != nil {
				return "", err
			}
			children = append(children, id)
		}
		// Meta downloads each image first: the carousel takes only
		// finished children.
		for _, id := range children {
			if err := c.waitIGContainer(ctx, id, pageToken); err != nil {
				return "", err
			}
		}
		id, err := container(url.Values{"media_type": {"CAROUSEL"}, "children": {strings.Join(children, ",")}, "caption": {caption}})
		if err != nil {
			return "", err
		}
		creation = id
	}
	if err := c.waitIGContainer(ctx, creation, pageToken); err != nil {
		return "", err
	}
	var res struct {
		ID string `json:"id"`
	}
	if err := c.do(ctx, http.MethodPost, igUserID+"/media_publish",
		url.Values{"access_token": {pageToken}, "creation_id": {creation}}, nil, "", &res); err != nil {
		return "", err
	}
	return res.ID, nil
}

// PostStat is one of the Page's recent posts and how people reacted.
type PostStat struct {
	ID        string
	Created   time.Time
	Format    string // foto | carrusel | video | texto | enlace
	Reactions int
	Comments  int
	Shares    int
}

// Engagement is reactions + comments + shares.
func (p PostStat) Engagement() int { return p.Reactions + p.Comments + p.Shares }

// RecentPosts reads the Page's last posts with their reaction, comment and
// share counts (pages_read_engagement; no insights metrics, which Meta
// keeps renaming).
func (c *Client) RecentPosts(ctx context.Context, pageID, pageToken string, limit int) ([]PostStat, error) {
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	var res struct {
		Data []struct {
			ID          string `json:"id"`
			CreatedTime string `json:"created_time"`
			Attachments struct {
				Data []struct {
					MediaType string `json:"media_type"`
					Type      string `json:"type"`
				} `json:"data"`
			} `json:"attachments"`
			Reactions struct {
				Summary struct {
					TotalCount int `json:"total_count"`
				} `json:"summary"`
			} `json:"reactions"`
			Comments struct {
				Summary struct {
					TotalCount int `json:"total_count"`
				} `json:"summary"`
			} `json:"comments"`
			Shares struct {
				Count int `json:"count"`
			} `json:"shares"`
		} `json:"data"`
	}
	err := c.get(ctx, pageID+"/posts", url.Values{"access_token": {pageToken}, "limit": {strconv.Itoa(limit)},
		"fields": {"id,created_time,attachments{media_type,type},reactions.summary(total_count).limit(0),comments.summary(total_count).limit(0),shares"}}, &res)
	if err != nil {
		return nil, err
	}
	out := make([]PostStat, 0, len(res.Data))
	for _, d := range res.Data {
		p := PostStat{ID: d.ID, Created: metaTime(d.CreatedTime), Format: "texto",
			Reactions: d.Reactions.Summary.TotalCount, Comments: d.Comments.Summary.TotalCount, Shares: d.Shares.Count}
		if len(d.Attachments.Data) > 0 {
			a := d.Attachments.Data[0]
			switch {
			case a.Type == "album" || strings.Contains(a.Type, "multi"):
				p.Format = "carrusel"
			case a.MediaType == "video" || strings.Contains(a.Type, "video"):
				p.Format = "video"
			case a.MediaType == "photo" || a.Type == "photo":
				p.Format = "foto"
			case a.MediaType == "link" || a.Type == "share":
				p.Format = "enlace"
			}
		}
		out = append(out, p)
	}
	return out, nil
}

// --- Catalog ---------------------------------------------------------------

// CatalogItem is a product as Meta's catalog wants it (vertical commerce).
type CatalogItem struct {
	RetailerID  string // stable: "odoo-<product.product id>"
	Title       string
	Description string
	Price       float64
	Currency    string // GTQ
	InStock     bool
	Link        string // where the product is (the business's site or Page)
	ImageLink   string // public image URL
}

// PageBusiness is the business portfolio that owns the Page ("" if none).
func (c *Client) PageBusiness(ctx context.Context, pageID, token string) (string, error) {
	var res struct {
		Business *struct {
			ID string `json:"id"`
		} `json:"business"`
	}
	if err := c.get(ctx, pageID, url.Values{"access_token": {token}, "fields": {"business"}}, &res); err != nil {
		return "", err
	}
	if res.Business == nil {
		return "", nil
	}
	return res.Business.ID, nil
}

// CreateCatalog creates a commerce catalog owned by the business.
func (c *Client) CreateCatalog(ctx context.Context, businessID, userToken, name string) (string, error) {
	var res struct {
		ID string `json:"id"`
	}
	err := c.postJSON(ctx, businessID+"/owned_product_catalogs", userToken, map[string]any{"name": name, "vertical": "commerce"}, &res)
	return res.ID, err
}

// SyncCatalog creates or updates items in the catalog (items_batch, which
// upserts by retailer id). It returns Meta's batch handles.
func (c *Client) SyncCatalog(ctx context.Context, catalogID, userToken string, items []CatalogItem) ([]string, error) {
	handles := []string{}
	for start := 0; start < len(items); start += 1000 { // Meta's batch size limit
		end := min(start+1000, len(items))
		reqs := make([]map[string]any, 0, end-start)
		for _, it := range items[start:end] {
			avail := "out of stock"
			if it.InStock {
				avail = "in stock"
			}
			cur := it.Currency
			if cur == "" {
				cur = "GTQ"
			}
			reqs = append(reqs, map[string]any{"method": "UPDATE", "data": map[string]any{
				"id": it.RetailerID, "title": it.Title, "description": it.Description,
				"availability": avail, "condition": "new", "price": fmt.Sprintf("%.2f %s", it.Price, cur),
				"link": it.Link, "image_link": it.ImageLink,
			}})
		}
		var res struct {
			Handles []string `json:"handles"`
		}
		if err := c.postJSON(ctx, catalogID+"/items_batch", userToken,
			map[string]any{"item_type": "PRODUCT_ITEM", "allow_upsert": true, "requests": reqs}, &res); err != nil {
			return handles, err
		}
		handles = append(handles, res.Handles...)
	}
	return handles, nil
}

// How long IGPublish waits for Meta to process a container, and how often
// it asks (tests shorten IGPollEvery).
var (
	IGPollEvery = 2 * time.Second
	IGWaitMax   = 90 * time.Second
)

// waitIGContainer polls a media container until Meta says FINISHED: until
// then media_publish fails ("Media ID is not available"). ERROR or EXPIRED
// end it with an error, and so does IGWaitMax.
func (c *Client) waitIGContainer(ctx context.Context, id, token string) error {
	deadline := time.Now().Add(IGWaitMax)
	for {
		var res struct {
			StatusCode string `json:"status_code"`
			Status     string `json:"status"`
		}
		if err := c.get(ctx, id, url.Values{"fields": {"status_code,status"}, "access_token": {token}}, &res); err != nil {
			return err
		}
		switch res.StatusCode {
		case "FINISHED", "PUBLISHED":
			return nil
		case "ERROR", "EXPIRED":
			return fmt.Errorf("meta: instagram no procesó la imagen (%s %s)", res.StatusCode, res.Status)
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("meta: instagram sigue procesando la imagen después de %s", IGWaitMax)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(IGPollEvery):
		}
	}
}
