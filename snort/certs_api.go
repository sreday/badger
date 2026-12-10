package snort

// Snort's side of certified.fyi: the few calls an issuing key may make.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// certifiedURL is where certificates are issued; tests point it at a stand-in.
var certifiedURL = "https://certified.fyi"

var certClient = &http.Client{Timeout: 60 * time.Second}

// certKey is one organisation's issuing key, as pasted on the tab.
type certKey struct {
	Key    string
	Org    uint
	Domain string
}

type certItem struct {
	Key         string `json:"idempotency_key"`
	Name        string `json:"name"`
	Email       string `json:"email"`
	Description string `json:"description"`
	Template    uint   `json:"template_id"`
}

type certBatch struct {
	EventKey string     `json:"event_key"`
	Name     string     `json:"event_name"`
	Date     string     `json:"event_date"`
	Location string     `json:"event_location"`
	Items    []certItem `json:"items"`
}

type certResult struct {
	Key    string `json:"idempotency_key"`
	Status string `json:"status"` // created, exists, invalid, error
	CertID string `json:"certificate_id"`
	Error  string `json:"error"`
}

// certCall makes one call and decodes the answer. An answer that is not a
// success comes back as an error in plain words, with certified.fyi's own
// reason when it gave one.
func certCall(method, path, key string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, certifiedURL+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := certClient.Do(req)
	if err != nil {
		return fmt.Errorf("certified.fyi could not be reached")
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		var e struct {
			Error string `json:"error"`
		}
		json.Unmarshal(data, &e)
		why := strings.TrimSpace(e.Error)
		if why == "" {
			why = strings.ToLower(http.StatusText(resp.StatusCode))
		}
		return fmt.Errorf("certified.fyi answered %q (%d)", why, resp.StatusCode)
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(data, out)
}

// certWhoami asks certified.fyi which organisation a key issues for.
func certWhoami(key string) (org uint, domain string, canIssue bool, err error) {
	var out struct {
		Org      uint   `json:"organisation_id"`
		Domain   string `json:"domain"`
		CanIssue bool   `json:"can_issue"`
	}
	err = certCall("GET", "/api/v0/issuing-key", key, nil, &out)
	return out.Org, out.Domain, out.CanIssue, err
}

func (k certKey) path(rest string) string {
	return "/api/v0/organisations/" + strconv.FormatUint(uint64(k.Org), 10) + rest
}

// issue sends one batch (at most 100 people). Safe to repeat: a person who
// already has their certificate comes back as "exists".
func (k certKey) issue(b certBatch) ([]certResult, error) {
	var out struct {
		Results []certResult `json:"results"`
	}
	if err := certCall("POST", k.path("/certificates/batch"), k.Key, b, &out); err != nil {
		return nil, err
	}
	return out.Results, nil
}

type certIssued struct {
	Key        string     `json:"idempotency_key"`
	CertID     string     `json:"certificate_id"`
	Name       string     `json:"name"`
	NotifiedAt *time.Time `json:"notified_at"`
}

// issued lists the event's live certificates.
func (k certKey) issued(eventKey string) ([]certIssued, error) {
	var all []certIssued
	for offset := 0; offset < 20000; offset += 100 {
		var out struct {
			Items []certIssued `json:"items"`
		}
		q := url.Values{"event_key": {eventKey}, "limit": {"100"}, "offset": {strconv.Itoa(offset)}}
		if err := certCall("GET", k.path("/certificates/issued?"+q.Encode()), k.Key, nil, &out); err != nil {
			return nil, err
		}
		all = append(all, out.Items...)
		if len(out.Items) < 100 {
			break
		}
	}
	return all, nil
}

type certAmend struct {
	ID     uint      `json:"id"`
	Key    string    `json:"idempotency_key"`
	From   string    `json:"from_name"`
	To     string    `json:"name"`
	Status string    `json:"status"` // applied, refused
	At     time.Time `json:"created_at"`
}

// amends lists what holders tried on the event's certificates.
func (k certKey) amends(eventKey string) ([]certAmend, error) {
	var all []certAmend
	for offset := 0; offset < 20000; offset += 100 {
		var out struct {
			Items []certAmend `json:"items"`
		}
		q := url.Values{"event_key": {eventKey}, "limit": {"100"}, "offset": {strconv.Itoa(offset)}}
		if err := certCall("GET", k.path("/amend-requests?"+q.Encode()), k.Key, nil, &out); err != nil {
			return nil, err
		}
		all = append(all, out.Items...)
		if len(out.Items) < 100 {
			break
		}
	}
	return all, nil
}

// replace corrects the name on a certificate: a new one takes its place.
func (k certKey) replace(certID, name string) (string, error) {
	var out struct {
		CertID string `json:"certificate_id"`
	}
	err := certCall("POST", k.path("/certificates/"+certID+"/replace"), k.Key, map[string]string{"name": name}, &out)
	return out.CertID, err
}
