// Copyright 2023 Paolo Fabio Zaino
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package crawler

import (
	"errors"
	"net/url"
	"strings"

	"github.com/PuerkitoBio/goquery"
)

var errInvalidDocumentBase = errors.New("invalid document base URL")

// resolveLinkDestination resolves a raw href against the document base. An
// absolute href is returned unchanged (except surrounding whitespace), which
// preserves the authoritative spelling of absolute links. Relative references
// use net/url's standards-compliant resolution.
func resolveLinkDestination(documentBaseURL, href string) (string, error) {
	href = strings.TrimSpace(href)
	if href == "" {
		return "", nil
	}
	ref, err := url.Parse(href)
	if err != nil {
		return "", err
	}
	if ref.IsAbs() {
		return href, nil
	}
	base, err := url.Parse(strings.TrimSpace(documentBaseURL))
	if err != nil || base.Scheme == "" || base.Host == "" {
		return "", errInvalidDocumentBase
	}
	return base.ResolveReference(ref).String(), nil
}

// documentBaseURL applies an HTML <base href> to the current document URL.
// An absent, malformed or non-HTTP(S) base is ignored; the document URL remains
// authoritative. The returned value is always an absolute URL when possible.
func documentBaseURL(documentURL string, doc *goquery.Document) string {
	documentURL = strings.TrimSpace(documentURL)
	if strings.TrimSpace(documentURL) == "" {
		return ""
	}
	if doc == nil {
		return documentURL
	}
	baseHref, ok := doc.Find("base[href]").First().Attr("href")
	if !ok || strings.TrimSpace(baseHref) == "" {
		return documentURL
	}
	resolved, err := resolveLinkDestination(documentURL, baseHref)
	if err != nil || resolved == "" {
		return documentURL
	}
	parsed, err := url.Parse(resolved)
	if err != nil || parsed.Host == "" {
		return documentURL
	}
	switch strings.ToLower(parsed.Scheme) {
	case "http", "https":
		return resolved
	default:
		// The HTML base URL contract is HTTP(S)-only. A base such as ftp://
		// must not retarget ordinary HTML link resolution.
		return documentURL
	}
}

// crawlDestination returns the absolute destination used for admission,
// navigation and duplicate checks. It falls back to the historical root-relative
// combination only for legacy LinkItems that were created without a resolved
// destination.
func crawlDestination(ctx *ProcessContext, item LinkItem) string {
	if destination := strings.TrimSpace(item.ResolvedLink); destination != "" {
		return destination
	}
	if resolved, err := resolveLinkDestination(item.PageURL, item.Link); err == nil && resolved != "" {
		return resolved
	}
	if destination, err := combineURLs(ctx.source.URL, item.Link); err == nil && strings.HasPrefix(item.Link, "/") {
		return destination
	}
	return strings.TrimSpace(item.Link)
}

func itemWithResolvedLink(ctx *ProcessContext, item LinkItem) LinkItem {
	if strings.TrimSpace(item.ResolvedLink) == "" {
		item.ResolvedLink = crawlDestination(ctx, item)
	}
	return item
}
