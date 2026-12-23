package meta

import (
	"context"
	"net/url"
	"strings"
	"time"

	"github.com/medpar/vocero/internal/social"
)

// How often and how long to ask whether Meta finished processing the media.
// Variables so that tests do not wait.
var (
	PollEvery = 5 * time.Second
	PollFor   = 10 * time.Minute
)

// Flow is how Instagram and Threads publish: fill a container, wait until Meta
// has fetched the media, then publish the container. Containers live 24 hours.
type Flow struct {
	API
	Create  string // path that makes containers
	Publish string // path that publishes them
	Status  string // field with the state: "status_code" or "status"
	Detail  string // field that says why it failed: "status" or "error_message"
	Post    *social.Post
	Prefix  string // separates the posts of one thread in Post.State
}

// Result is what publishing a container answers.
type Result struct {
	ID    ID     `json:"id"`
	Issue string `json:"config_issue"`
}

// Container makes a container, or returns the one an earlier attempt saved
// under key.
func (f Flow) Container(ctx context.Context, key string, form url.Values) (string, error) {
	key = f.Prefix + "container" + key
	if id := f.Post.State[key]; id != "" {
		return id, nil
	}
	var out Result
	if err := f.API.Post(ctx, f.Create, form, &out); err != nil {
		return "", err
	}
	if out.ID == "" {
		return "", social.Errf(social.Transient, "Meta accepted the media but sent no id.")
	}
	return string(out.ID), f.Post.Save(key, string(out.ID))
}

// Wait blocks until a container can be published. live means that an earlier
// attempt already published it.
func (f Flow) Wait(ctx context.Context, container string) (live bool, err error) {
	err = social.Poll(ctx, PollEvery, PollFor, func() (bool, error) {
		state, detail, err := f.state(ctx, container)
		if social.KindOf(err) == social.Invalid { // Meta forgot it
			state = "EXPIRED"
		} else if err != nil {
			return false, err
		}
		switch state {
		case "FINISHED":
			return true, nil
		case "PUBLISHED":
			live = true
			return true, nil
		case "EXPIRED":
			if err := f.reset(); err != nil {
				return false, err
			}
			return false, social.Errf(social.Transient, "Meta dropped the upload, because it keeps them for 24 hours only. It will be sent again.")
		case "ERROR":
			if err := f.reset(); err != nil {
				return false, err
			}
			return false, f.Faults.explain(detail)
		}
		return false, nil
	})
	return live, err
}

// Run publishes a container. find looks the post up when it went out but the
// answer with its id was lost. A Result without an ID means that the post is
// live and find did not see it.
func (f Flow) Run(ctx context.Context, container string, find func() (string, error)) (Result, error) {
	live, err := f.Wait(ctx, container)
	if err != nil {
		return Result{}, err
	}
	var out Result
	if !live {
		err = f.Call(ctx, social.Request{URL: f.Publish, Form: url.Values{"creation_id": {container}}, Publishes: true}, &out)
		if err == nil && out.ID != "" {
			return out, f.Post.Save(f.Prefix+"id", string(out.ID))
		}
		if err != nil && social.KindOf(err) != social.Uncertain {
			return Result{}, err
		}
		// No usable answer. The container knows whether the post went out.
		state, _, serr := f.state(ctx, container)
		switch {
		case serr == nil && state == "FINISHED":
			return Result{}, social.Errf(social.Transient, "Meta did not publish the post and gave no reason.")
		case serr != nil || state != "PUBLISHED":
			if err == nil {
				err = social.Errf(social.Uncertain, "Meta did not say whether the post was published.").WithFix("Check the account before you retry.")
			}
			return Result{}, err
		}
	}
	id, err := find()
	if err != nil || id == "" {
		return Result{}, err
	}
	return Result{ID: ID(id)}, f.Post.Save(f.Prefix+"id", id)
}

func (f Flow) state(ctx context.Context, container string) (state, detail string, err error) {
	var out map[string]any
	if err := f.Get(ctx, "/"+container, url.Values{"fields": {f.Status + "," + f.Detail}}, &out); err != nil {
		return "", "", err
	}
	state, _ = out[f.Status].(string)
	detail, _ = out[f.Detail].(string)
	return state, detail, nil
}

// reset forgets the containers of this post, so the next attempt uploads again.
func (f Flow) reset() error {
	for k, v := range f.Post.State {
		if v != "" && strings.HasPrefix(k, f.Prefix+"container") {
			if err := f.Post.Save(k, ""); err != nil {
				return err
			}
		}
	}
	return nil
}
