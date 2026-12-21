package projectplanning

import (
	"cmp"
	"crypto/sha256"
	"fmt"
	"net/url"
	"slices"
	"strings"
)

type linkInput struct {
	Kind string `json:"kind"`
	URL  string `json:"url"`
}

const basecampURL = "https://3.basecamp.com"

var linkRoutes = map[string]string{
	"task_list":   "todolists",
	"task":        "todos",
	"card_table":  "card_tables",
	"card_column": "card_tables/columns",
	"card":        "card_tables/cards",
}

func (p *Preview) mapLinks(row record) ([]Link, error) {
	var links []Link
	seen := map[string]bool{}
	if len(row.Links) == 0 && row.Kind != "card_move" {
		p.addGap("incomplete", "links_missing", &row.Ref)
	}
	for _, evidence := range row.Links {
		if (evidence.Kind != "current" && evidence.Kind != "historical") ||
			evidence.URL == "" || len(evidence.URL) > 2048 || seen[evidence.URL] {
			return nil, inconsistent("invalid or duplicate link evidence")
		}
		seen[evidence.URL] = true
		urlValue, err := url.Parse(evidence.URL)
		if err != nil || urlValue.Scheme == "" || urlValue.Host == "" || urlValue.User != nil {
			return nil, inconsistent("invalid link URL")
		}
		link := Link{
			Kind: evidence.Kind, Digest: fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(evidence.URL))),
		}
		scopePath := "/" + p.Scope.AccountID + "/buckets/" + p.Scope.ProjectID + "/"
		if strings.EqualFold(urlValue.Hostname(), "3.basecamp.com") {
			parts := strings.SplitN(strings.TrimPrefix(urlValue.Path, "/"), "/", 4)
			if len(parts) >= 3 && parts[1] == "buckets" &&
				(parts[0] != p.Scope.AccountID || parts[2] != p.Scope.ProjectID) {
				return nil, inconsistent("source link is outside the selected account or project")
			}
		}
		// Expose only exact, query-free URLs addressing this record. Other
		// forms remain comparable by digest without exposing the original URL.
		address := row.Ref
		fragment := ""
		if row.Kind == "comment" {
			address = *row.Parent
			fragment = "#__recording_" + row.ID
		}
		if route := linkRoutes[address.Kind]; route != "" &&
			evidence.URL == basecampURL+scopePath+route+"/"+address.ID+fragment {
			link.URL = evidence.URL
		} else if recognized := recognizedLinkPath(urlValue, scopePath); recognized &&
			(urlValue.Path != scopePath+linkRoutes[address.Kind]+"/"+address.ID ||
				(strings.HasPrefix(urlValue.Fragment, "__recording_") && "#"+urlValue.Fragment != fragment)) {
			return nil, inconsistent("source link points at a different record")
		}
		if link.URL == "" {
			code := "link_format"
			if evidence.Kind == "historical" {
				code = "historical_link_format"
			}
			// Multiple links of the same kind can share one gap.
			if !slices.ContainsFunc(links, func(previous Link) bool {
				return previous.Kind == link.Kind && previous.URL == ""
			}) {
				p.addGap("unsupported", code, &row.Ref)
			}
		}
		links = append(links, link)
	}
	slices.SortFunc(links, func(a, b Link) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Digest, b.Digest))
	})
	return links, nil
}

func recognizedLinkPath(value *url.URL, scopePath string) bool {
	if !strings.EqualFold(value.Hostname(), "3.basecamp.com") || !strings.HasPrefix(value.Path, scopePath) {
		return false
	}
	relative := strings.TrimPrefix(value.Path, scopePath)
	route, id, found := strings.Cut(relative, "/")
	if !found {
		return false
	}
	if subroute, remainder, found := strings.Cut(id, "/"); found {
		route += "/" + subroute
		id = remainder
	}
	if !validID(id) {
		return false
	}
	for _, known := range linkRoutes {
		if route == known {
			return true
		}
	}
	return false
}
