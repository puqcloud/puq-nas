// SPDX-License-Identifier: GPL-3.0-or-later

package providers

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/puqcloud/puq-nas/internal/remotestorage"
)

// S3Provider implements remotestorage.Provider for S3 / S3-compatible object storage using stdlib AWS SigV4.
type S3Provider struct{}

func (S3Provider) Type() remotestorage.Type { return remotestorage.TypeS3 }

func validateS3Spec(cfg remotestorage.Config) (string, string, string, error) {
	ep := strings.TrimSpace(cfg.Endpoint)
	if ep == "" {
		ep = strings.TrimSpace(cfg.Server)
	}
	bucket := strings.Trim(strings.TrimSpace(cfg.Bucket), "/")
	if ep == "" || bucket == "" {
		return "", "", "", errors.New("S3 endpoint/server and bucket are required")
	}
	if !strings.HasPrefix(ep, "http://") && !strings.HasPrefix(ep, "https://") {
		scheme := "https://"
		if cfg.UseSSL != nil && !*cfg.UseSSL {
			scheme = "http://"
		}
		ep = scheme + ep
	}
	region := strings.TrimSpace(cfg.Region)
	if region == "" {
		region = "us-east-1"
	}
	return strings.TrimRight(ep, "/"), bucket, region, nil
}

func hmacSHA256(key []byte, data string) []byte {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(data))
	return mac.Sum(nil)
}

func signS3RequestV4(req *http.Request, accessKey, secretKey, region string, now time.Time) {
	amzDate := now.UTC().Format("20060102T150405Z")
	dateStamp := now.UTC().Format("20060102")
	emptyHash := "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

	req.Header.Set("x-amz-date", amzDate)
	req.Header.Set("x-amz-content-sha256", emptyHash)
	req.Header.Set("Host", req.URL.Host)

	canonicalURI := req.URL.EscapedPath()
	if canonicalURI == "" {
		canonicalURI = "/"
	}
	canonicalHeaders := fmt.Sprintf("host:%s\nx-amz-content-sha256:%s\nx-amz-date:%s\n", req.URL.Host, emptyHash, amzDate)
	signedHeaders := "host;x-amz-content-sha256;x-amz-date"
	canonicalRequest := strings.Join([]string{
		req.Method,
		canonicalURI,
		req.URL.RawQuery,
		canonicalHeaders,
		signedHeaders,
		emptyHash,
	}, "\n")

	sum := sha256.Sum256([]byte(canonicalRequest))
	scope := fmt.Sprintf("%s/%s/s3/aws4_request", dateStamp, region)
	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		scope,
		hex.EncodeToString(sum[:]),
	}, "\n")

	kDate := hmacSHA256([]byte("AWS4"+secretKey), dateStamp)
	kRegion := hmacSHA256(kDate, region)
	kService := hmacSHA256(kRegion, "s3")
	kSigning := hmacSHA256(kService, "aws4_request")
	sig := hex.EncodeToString(hmacSHA256(kSigning, stringToSign))

	auth := fmt.Sprintf("AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s", accessKey, scope, signedHeaders, sig)
	req.Header.Set("Authorization", auth)
}

func (S3Provider) TestConnection(ctx context.Context, cfg remotestorage.Config, secret string) (remotestorage.Usage, error) {
	ep, bucket, region, err := validateS3Spec(cfg)
	if err != nil {
		return remotestorage.Usage{}, err
	}
	targetURL := fmt.Sprintf("%s/%s?list-type=2&max-keys=1", ep, url.PathEscape(bucket))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return remotestorage.Usage{Online: false, Error: err.Error()}, err
	}
	accessKey := strings.TrimSpace(cfg.AuthID)
	if accessKey == "" {
		accessKey = strings.TrimSpace(cfg.Username)
	}
	if accessKey != "" && secret != "" {
		signS3RequestV4(req, accessKey, secret, region, time.Now().UTC())
	}
	client := &http.Client{
		Timeout: 6 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: cfg.UseSSL != nil && !*cfg.UseSSL},
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return remotestorage.Usage{Online: false, Error: err.Error()}, err
	}
	_ = resp.Body.Close()
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return remotestorage.Usage{Online: true}, nil
	}
	err = fmt.Errorf("S3 endpoint returned HTTP %d", resp.StatusCode)
	return remotestorage.Usage{Online: false, Error: err.Error()}, err
}

func (S3Provider) Mount(_ context.Context, _ remotestorage.Config) error   { return nil }
func (S3Provider) Unmount(_ context.Context, _ remotestorage.Config) error { return nil }

func (p S3Provider) Usage(ctx context.Context, cfg remotestorage.Config, secret string) (remotestorage.Usage, error) {
	return p.TestConnection(ctx, cfg, secret)
}
