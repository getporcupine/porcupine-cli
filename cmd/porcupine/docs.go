package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/getporcupine/porcupine-cli/cmd/porcupine/docsearch"
	"github.com/urfave/cli/v3"
)

//go:embed docs_gen.json
var offlineDocs []byte

func docsCommand() *cli.Command {
	return &cli.Command{
		Name: "docs", Usage: "Search and read the instance's documentation (with an offline fallback)",
		Commands: []*cli.Command{
			{
				Name: "search", Usage: "Find relevant documentation sections", ArgsUsage: "QUERY",
				Action: func(ctx context.Context, c *cli.Command) error {
					query := strings.TrimSpace(strings.Join(c.Args().Slice(), " "))
					if query == "" {
						return fmt.Errorf("docs search requires a query")
					}
					return runDocsRequest(ctx, c, "/docs/search", url.Values{"q": {query}}, "application/json", func(corpus *docsearch.Corpus) error {
						hits, err := corpus.Search(query)
						if err != nil {
							return err
						}
						return json.NewEncoder(c.Root().Writer).Encode(hits)
					})
				},
			},
			{
				Name: "read", Usage: "Read a page or a specific section", ArgsUsage: "PAGE[#SECTION]",
				Action: func(ctx context.Context, c *cli.Command) error {
					if c.NArg() != 1 {
						return fmt.Errorf("docs read requires PAGE[#SECTION]")
					}
					page, section, _ := strings.Cut(c.Args().First(), "#")
					segments := strings.Split(page, "/")
					for i, segment := range segments {
						if segment == "" || segment == "." || segment == ".." || strings.ContainsAny(segment, "\\?#") {
							return fmt.Errorf("docs read requires a documentation page ID")
						}
						segments[i] = url.PathEscape(segment)
					}
					query := url.Values{}
					if section != "" {
						query.Set("section", section)
					}
					return runDocsRequest(ctx, c, "/docs/"+strings.Join(segments, "/"), query, "text/markdown", func(corpus *docsearch.Corpus) error {
						body, err := corpus.Read(page, section)
						if err != nil {
							return err
						}
						_, err = io.WriteString(c.Root().Writer, body)
						return err
					})
				},
			},
		},
	}
}

func runDocsRequest(ctx context.Context, c *cli.Command, path string, query url.Values, accept string, offline func(*docsearch.Corpus) error) error {
	origin, err := parseInstanceOrigin(c.Root().String("url"))
	if err != nil {
		return err
	}
	endpoint := origin + path
	if len(query) > 0 {
		endpoint += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", accept)
	resp, err := newNoRedirectClient(5 * time.Second).Do(req)
	if err != nil {
		if ctx.Err() != nil || !docsConnectivityError(err) {
			return err
		}
		fmt.Fprintln(c.Root().ErrWriter, "Instance documentation unreachable; using embedded CLI documentation.")
		corpus, err := docsearch.New(offlineDocs)
		if err != nil {
			return fmt.Errorf("load embedded documentation: %w", err)
		}
		return offline(corpus)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return responseError(operation{Method: http.MethodGet, Path: path}, resp, "")
	}
	_, err = io.Copy(c.Root().Writer, resp.Body)
	return err
}

func docsConnectivityError(err error) bool {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		err = urlErr.Err
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var networkErr *net.OpError
	var dnsErr *net.DNSError
	return errors.As(err, &networkErr) || errors.As(err, &dnsErr)
}
