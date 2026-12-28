package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/sigv4"
)

// tryStorage writes a small file to the owner's S3, reads it back and deletes it, as the server will. server holds the
// server's settings (containers.OwnStorage).
func tryStorage(ctx context.Context, server map[string]string) error {
	//paperboat:allow-source-policy default-http owner=pbh reason=owned-bounded-timeout-no-redirect
	return tryStorageWith(ctx, http.DefaultTransport, server) // it follows the proxy the owner gave
}

func tryStorageWith(ctx context.Context, transport http.RoundTripper, server map[string]string) error {
	const prefix = "PAPERBOAT_DIAGNOSTICS_OBJECT_"
	target, err := url.Parse(server[prefix+"ENDPOINT"])
	if err != nil {
		return err
	}
	target.Path = "/paperboat-check/" + rand.Text()
	if bucket := server[prefix+"BUCKET"]; server["PAPERBOAT_DIAGNOSTICS_FORCE_PATH_STYLE"] == "true" {
		target.Path = "/" + bucket + target.Path
	} else {
		target.Host = bucket + "." + target.Host
	}
	target.RawPath = sigv4.Path(target.Path)
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	call := func(method string, body []byte) ([]byte, error) {
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		request, err := http.NewRequestWithContext(ctx, method, target.String(), bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		sigv4.Sign(request, server["PAPERBOAT_DIAGNOSTICS_ACCESS_KEY"], server["PAPERBOAT_DIAGNOSTICS_SECRET_KEY"], server[prefix+"REGION"], sigv4.Hash(body), time.Now())
		response, err := client.Do(request)
		if err != nil {
			var place *url.Error
			if errors.As(err, &place) { // without the address, which names the check's file
				err = place.Err
			}
			if missing := (*net.DNSError)(nil); errors.As(err, &missing) && missing.IsNotFound {
				return nil, fmt.Errorf("the name %s was not found; check the endpoint", target.Host)
			}
			return nil, fmt.Errorf("%s does not answer: %w", target.Host, err)
		}
		defer response.Body.Close()
		answer, err := io.ReadAll(io.LimitReader(response.Body, 64<<10))
		if err != nil {
			return nil, err
		}
		if response.StatusCode/100 != 2 {
			var said struct{ Code, Message string }
			if xml.Unmarshal(answer, &said) == nil && said.Code != "" {
				switch said.Code {
				case "InvalidAccessKeyId", "SignatureDoesNotMatch":
					return nil, fmt.Errorf("the access key or secret key was refused (%s)", said.Code)
				case "NoSuchBucket":
					return nil, fmt.Errorf("the bucket was not found (%s)", said.Code)
				}
				return nil, fmt.Errorf("%s: %s", said.Code, said.Message)
			}
			return nil, fmt.Errorf("it answered %s", response.Status)
		}
		return answer, nil
	}
	content := []byte("paperboat storage check")
	if _, err := call(http.MethodPut, content); err != nil {
		return fmt.Errorf("a file could not be written: %w", err)
	}
	back, err := call(http.MethodGet, nil)
	if err != nil {
		err = fmt.Errorf("a file could not be read back: %w", err)
	} else if !bytes.Equal(back, content) {
		err = errors.New("the file read back is not what was written")
	}
	if _, deleteErr := call(http.MethodDelete, nil); err == nil && deleteErr != nil {
		err = fmt.Errorf("a file could not be deleted: %w", deleteErr)
	}
	return err
}
