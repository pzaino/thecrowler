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

// This file owns web-specific browser lifecycle, navigation, extraction, event collection, screenshots, and browser session cleanup.
package crawler

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"image"
	"image/png"
	"math"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/PuerkitoBio/goquery"
	"github.com/abadojack/whatlanggo"

	"github.com/aws/aws-sdk-go-v2/aws"
	awscfg "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	browser "github.com/pzaino/thecrowler/v2/pkg/browser"
	cmn "github.com/pzaino/thecrowler/v2/pkg/common"
	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
	cdb "github.com/pzaino/thecrowler/v2/pkg/database"
	detect "github.com/pzaino/thecrowler/v2/pkg/detection"
	exi "github.com/pzaino/thecrowler/v2/pkg/exprterpreter"
	scraper "github.com/pzaino/thecrowler/v2/pkg/scraper"
	tse "github.com/pzaino/thecrowler/v2/pkg/timeseries"
	"github.com/pzaino/thecrowler/v2/pkg/vdi"

	gohtml "golang.org/x/net/html"
)

// ConnectToVDI is responsible for connecting to the CROWler VDI Instance
func (ctx *ProcessContext) ConnectToVDI(sel vdi.SeleniumInstance) error {
	if err := ctx.checkCrawlFence(); err != nil {
		return err
	}
	if err := ctx.requireSessionCommand(); err != nil {
		return err
	}
	var err error
	var browserType int
	if ctx.config.Crawler.Platform == optBrowsingMobile {
		browserType = 1
	}
	cmn.DebugMsg(cmn.DbgLvlDebug, "[DEBUG-ConnectToVDI] Connecting to VDI %s...", sel.Config.Name)
	ctx.wd, err = vdi.ConnectVDI(ctx, sel, browserType)
	if err != nil {
		//(*ctx.sel) <- sel
		cmn.DebugMsg(cmn.DbgLvlError, vdi.VDIConnError, err)
		return err
	}
	ctx.ResetVDITerminationVerification()
	ctx.Status.SetVDISID(ctx.wd.SessionID()) // Update the report with the current VDI session ID
	cmn.DebugMsg(cmn.DbgLvlDebug1, "[DEBUG-ConnectToVDI] Connected to VDI successfully.")
	return nil
}

// quarantineUncertainNavigation records an unsettled remote operation and,
// when the browser error carries one, preserves its completion channel for the
// pool's bounded recovery workflow.
func (ctx *ProcessContext) quarantineUncertainNavigation(reason string, err error) {
	var uncertain *browser.UncertainNavigationError
	if errors.As(err, &uncertain) && uncertain != nil && uncertain.Done() != nil {
		ctx.quarantineUnsettledWithCompletion(reason, uncertain.Done())
		return
	}
	ctx.quarantineUnsettledSession(reason)
}

// RefreshVDIConnection is responsible for refreshing the Selenium connection
func (ctx *ProcessContext) RefreshVDIConnection(sel vdi.SeleniumInstance) error {
	if err := ctx.checkCrawlFence(); err != nil {
		return err
	}
	if err := ctx.requireSessionCommand(); err != nil {
		return err
	}
	if abortErr := ctx.GetVDIAbortError(); abortErr != nil {
		return abortErr
	}
	// A refresh must reconnect to the VDI selected and validated at source
	// start. Reject a caller-provided instance that would retarget the
	// Selenium endpoint or browser family, then use the pinned effective
	// instance so proxy/session settings cannot drift.
	if err := cfg.ValidateLeasedVDIIdentity(ctx.SelInstance.Config, sel.Config); err != nil {
		return fmt.Errorf("refresh VDI does not match the pinned source session: %w", err)
	}
	sel = ctx.SelInstance
	if ctx.wd == nil {
		return fmt.Errorf("refresh VDI connection: WebDriver is nil")
	}
	title, err := ctx.wd.Title()
	if err != nil {
		var browserType int
		if ctx.config.Crawler.Platform == optBrowsingMobile {
			browserType = 1
		}
		// Reconnect only through the verified ResetVDI path: the old session
		// must be proven terminated before a replacement is created.
		if resetErr := vdi.ResetVDI(ctx, browserType); resetErr != nil {
			ctx.updateSourceState(resetErr)
			cmn.DebugMsg(cmn.DbgLvlError, "re-"+vdi.VDIConnError, resetErr)
			return resetErr
		}
		title = ""
	}
	cmn.DebugMsg(cmn.DbgLvlDebug3, "[DEBUG-RefreshVDIConnection] Refreshed VDI connection, current page title: %s", title)
	return nil
}

// KeepSessionAlive is a dummy function that keeps the WebDriver session alive.
// It's used to prevent the WebDriver session from timing out.
func KeepSessionAlive(wd vdi.WebDriver) error {
	if wd == nil {
		return errors.New("WebDriver is nil, cannot keep session alive")
	}

	// Check if we have a SessionID
	sessionID := wd.SessionID()
	if strings.TrimSpace(sessionID) == "" {
		return fmt.Errorf("invalid parameters: WebDriver SessionID is empty, unable to find session with id")
	}
	cmn.DebugMsg(cmn.DbgLvlDebug5, "[DEBUG-KeepAlive] Refreshing session with ID '%s'...", sessionID)

	// Keep session alive
	titleStr, err := wd.Title()
	if err != nil {
		return fmt.Errorf("failed to keep session alive: %v", err)
	}
	cmn.DebugMsg(cmn.DbgLvlDebug5, "[DEBUG-KeepAlive] Sent 'Keep Session Alive' command for page '%s'", titleStr)

	return nil
}

// ResetSiteSession resets the site session by deleting all cookies and local storage
func ResetSiteSession(ctx *ProcessContext) error {
	if err := ctx.requireSessionCommand(); err != nil {
		return err
	}
	// Check if session is still valid
	if ctx.wd == nil {
		return errors.New("Data Collection Session is nil")
	}

	// Clear cookies
	for name := range ctx.CollectedCookies {
		err := ctx.wd.DeleteCookie(name)
		if err != nil {
			cmn.DebugMsg(cmn.DbgLvlError, "Failed to delete cookie '%s': %v", name, err)
		}
	}

	// Clear local storage
	_, _ = ctx.wd.ExecuteScript("window.localStorage.clear();", nil)

	// Clear session storage
	_, _ = ctx.wd.ExecuteScript("window.sessionStorage.clear();", nil)

	// Clear IndexedDB (if applicable)
	_, _ = ctx.wd.ExecuteScript("indexedDB.databases().then(dbs => dbs.forEach(db => indexedDB.deleteDatabase(db.name)));", nil)

	_ = cleanUpBrowser(ctx.wd)

	return nil
}

// TakeScreenshot takes a screenshot of the current page and saves it to the filesystem
func (ctx *ProcessContext) TakeScreenshot(wd vdi.WebDriver, url string, indexID uint64) {
	if ctx == nil || ctx.wd == nil || ctx.VDIReturned {
		return
	}
	if err := ctx.checkCrawlFence(); err != nil {
		return
	}
	if err := ctx.requireSessionCommand(); err != nil {
		return
	}
	// Take screenshot if enabled
	takeScreenshot := false

	tmpURL1 := strings.ToLower(strings.TrimSpace(url))
	tmpURL2 := strings.ToLower(strings.TrimSpace(ctx.source.URL))

	if tmpURL1 == tmpURL2 {
		takeScreenshot = ctx.config.Crawler.SourceScreenshot
	} else {
		takeScreenshot = ctx.config.Crawler.FullSiteScreenshot
	}

	if takeScreenshot {
		if docURL, probeErr := ctx.probeCurrentDocumentURL(); probeErr == nil {
			if isBrowserNavigationErrorDocumentURL(docURL) {
				cmn.DebugMsg(cmn.DbgLvlWarn,
					"refusing screenshot of browser-generated error document: %s", boundedOutcomeURL(docURL))
				return
			}
		} else if navigationProbeIsFatal(probeErr) {
			cmn.DebugMsg(cmn.DbgLvlWarn, "refusing screenshot after document inspection error: %v", probeErr)
			return
		}
		if outcome := ctx.currentDocumentOutcomeSnapshot(); outcome != nil && outcome.ErrorDocument {
			cmn.DebugMsg(cmn.DbgLvlWarn, "refusing screenshot of browser-generated error document")
			return
		}
		// Create imageName using the hash. Adding a suffix like '.png' is optional depending on your use case.
		sid := strconv.FormatUint(ctx.source.ID, 10)
		imageName := "s" + sid + "-" + generateUniqueName(url, "-desktop")
		cmn.DebugMsg(cmn.DbgLvlDebug, "Taking screenshot: %s", imageName)
		cmn.DebugMsg(cmn.DbgLvlDebug, "Taking screenshot of %s...", url)
		ss, err := TakeScreenshot(&wd, imageName, ctx.config.Crawler.ScreenshotMaxHeight)
		if err != nil {
			cmn.DebugMsg(cmn.DbgLvlError, "taking screenshot: %v", err)
		}
		ss.IndexID = indexID
		if ss.IndexID == 0 {
			ss.IndexID = ctx.fpIdx
		}

		// Update DB SearchIndex Table with the screenshot filename
		dbx := *ctx.db
		err = insertScreenshotWithTimeSeries(dbx, ss, ctx.GetConfig())
		if err != nil {
			cmn.DebugMsg(cmn.DbgLvlError, "updating database with screenshot URL: %v", err)
		}
	}
}

// generateImageName generates a unique name for a web object using the URL and the type
func generateUniqueName(url string, imageType string) string {
	// Hash the URL using SHA-256
	hasher := sha256.New()
	hasher.Write([]byte(url + imageType))
	hashBytes := hasher.Sum(nil)

	// Convert the hash to a hexadecimal string
	hashStr := hex.EncodeToString(hashBytes)

	// Create imageName using the hash. Adding a suffix like '.png' is optional depending on your use case.
	imageName := fmt.Sprintf("%s.png", hashStr)

	return imageName
}

// insertScreenshot inserts a screenshot into the database
func insertScreenshot(db cdb.Handler, screenshot Screenshot) error {
	if screenshot.IndexID == 0 {
		return errors.New("index ID is required")
	}

	_, err := db.Exec(`
        INSERT INTO Screenshots (
            index_id,
            screenshot_link,
            height,
            width,
            byte_size,
            thumbnail_height,
            thumbnail_width,
            thumbnail_link,
            format
        )
        SELECT $1, $2, $3, $4, $5, $6, $7, $8, $9
        WHERE NOT EXISTS (
            SELECT 1 FROM Screenshots
            WHERE index_id = $1 AND screenshot_link = $2
        );
    `,
		screenshot.IndexID,
		screenshot.ScreenshotLink,
		screenshot.Height,
		screenshot.Width,
		screenshot.ByteSize,
		screenshot.ThumbnailHeight,
		screenshot.ThumbnailWidth,
		screenshot.ThumbnailLink,
		screenshot.Format,
	)
	return err
}

func insertScreenshotWithTimeSeries(db cdb.Handler, screenshot Screenshot, currCfg *cfg.Config) (retErr error) {
	if screenshot.IndexID == 0 {
		return errors.New("index ID is required")
	}
	txCtx, cancelTx := cdb.TransactionContext(context.Background(), currCfg)
	defer cancelTx()
	tx, err := db.BeginTx(txCtx, nil)
	if err != nil {
		return cdb.NormalizeTransactionError(txCtx, err)
	}
	defer func() {
		_ = tx.Rollback()
		retErr = cdb.NormalizeTransactionError(txCtx, retErr)
	}()
	emitter := newCrawlerIndexedArtifactEmitter(tx, currCfg)
	snapshot, err := emitter.LoadEnabledMetricSnapshot()
	if err != nil {
		return err
	}
	var screenshotID uint64
	err = tx.QueryRow(`
		WITH inserted AS (
			INSERT INTO Screenshots (
				index_id, screenshot_link, height, width, byte_size,
				thumbnail_height, thumbnail_width, thumbnail_link, format
			)
			SELECT $1, $2, $3, $4, $5, $6, $7, $8, $9
			WHERE NOT EXISTS (SELECT 1 FROM Screenshots WHERE index_id = $1 AND screenshot_link = $2)
			RETURNING screenshot_id
		)
		SELECT screenshot_id FROM inserted
		UNION ALL
		SELECT screenshot_id FROM Screenshots WHERE index_id = $1 AND screenshot_link = $2
		LIMIT 1`, screenshot.IndexID, screenshot.ScreenshotLink, screenshot.Height,
		screenshot.Width, screenshot.ByteSize, screenshot.ThumbnailHeight, screenshot.ThumbnailWidth,
		screenshot.ThumbnailLink, screenshot.Format).Scan(&screenshotID)
	if err != nil {
		return err
	}
	if screenshot.LocationHash == "" {
		locationHash := sha256.Sum256([]byte(screenshot.ScreenshotLink))
		screenshot.LocationHash = hex.EncodeToString(locationHash[:])
	}
	metadata := map[string]interface{}{
		"format": screenshot.Format, "byte_size": screenshot.ByteSize, "height": screenshot.Height,
		"width": screenshot.Width, "thumbnail_height": screenshot.ThumbnailHeight,
		"thumbnail_width": screenshot.ThumbnailWidth, "location": screenshot.ScreenshotLink,
		"thumbnail_location": screenshot.ThumbnailLink, "content_hash": screenshot.ContentHash,
		"location_hash": screenshot.LocationHash,
	}
	observedAt := time.Now().UTC()
	for _, kind := range []cfg.TimeSeriesSourceKind{cfg.TimeSeriesSourceScreenshot, cfg.TimeSeriesSourceFile} {
		if err = emitPersistedArtifact(tx, currCfg, snapshot, tse.IndexedArtifactInput{
			SourceKind: kind, IndexID: screenshot.IndexID, RowID: screenshotID,
			ObjectType: string(kind), ObjectID: screenshotID, SubjectKey: screenshot.ScreenshotLink,
			Name: filepath.Base(screenshot.ScreenshotLink), RawValue: screenshot.ScreenshotLink,
			Value: metadata, Attributes: metadata, Details: metadata, Hash: screenshot.ContentHash,
			ObservedAt: observedAt, SourceUpdatedAt: &observedAt,
		}); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// TakeScreenshot is responsible for taking a screenshot of the current page
func TakeScreenshot(wd *vdi.WebDriver, filename string, maxHeight int) (Screenshot, error) {
	ss := Screenshot{}

	// Execute JavaScript to get the viewport height and width
	windowHeight, windowWidth, err := getWindowSize(wd)
	if err != nil {
		return Screenshot{}, err
	}

	totalHeight, err := getTotalHeight(wd)
	if err != nil {
		return Screenshot{}, err
	}
	if maxHeight > 0 && totalHeight > maxHeight {
		totalHeight = maxHeight
	}

	screenshots, err := captureScreenshots(wd, totalHeight, windowHeight)
	if err != nil {
		return Screenshot{}, err
	}

	finalImg, err := stitchScreenshots(screenshots, windowWidth, totalHeight)
	if err != nil {
		return Screenshot{}, err
	}

	screenshot, err := encodeImage(finalImg)
	if err != nil {
		return Screenshot{}, err
	}

	location, err := saveScreenshot(filename, screenshot)
	if err != nil {
		return Screenshot{}, err
	}

	ss.ScreenshotLink = location
	ss.Format = "png"
	ss.Width = windowWidth
	ss.Height = totalHeight
	ss.ByteSize = len(screenshot)
	contentHash := sha256.Sum256(screenshot)
	ss.ContentHash = hex.EncodeToString(contentHash[:])
	locationHash := sha256.Sum256([]byte(location))
	ss.LocationHash = hex.EncodeToString(locationHash[:])

	return ss, nil
}

func getWindowSize(wd *vdi.WebDriver) (int, int, error) {
	// Execute JavaScript to get the viewport height and width
	viewportSizeScript := "return [window.innerHeight, window.innerWidth]"
	viewportSizeRes, err := (*wd).ExecuteScript(viewportSizeScript, nil)
	if err != nil {
		return 0, 0, err
	}
	viewportSize, ok := viewportSizeRes.([]interface{})
	if !ok || len(viewportSize) != 2 {
		return 0, 0, fmt.Errorf("unexpected result format for viewport size: %+v", viewportSizeRes)
	}
	windowHeight, err := strconv.Atoi(fmt.Sprint(viewportSize[0]))
	if err != nil {
		return 0, 0, err
	}
	windowWidth, err := strconv.Atoi(fmt.Sprint(viewportSize[1]))
	if err != nil {
		return 0, 0, err
	}
	return windowHeight, windowWidth, nil
}

func getTotalHeight(wd *vdi.WebDriver) (int, error) {
	// Execute JavaScript to get the total height of the page
	totalHeightScript := "return document.body.parentNode.scrollHeight"
	totalHeightRes, err := (*wd).ExecuteScript(totalHeightScript, nil)
	if err != nil {
		return 0, err
	}
	totalHeight, err := strconv.Atoi(fmt.Sprint(totalHeightRes))
	if err != nil {
		return 0, err
	}
	return totalHeight, nil
}

func captureScreenshots(wd *vdi.WebDriver, totalHeight, windowHeight int) ([][]byte, error) {
	var screenshots [][]byte
	for y := 0; y < totalHeight; y += windowHeight {
		// Scroll to the next part of the page
		scrollScript := fmt.Sprintf("window.scrollTo(0, %d);", y)
		_, err := (*wd).ExecuteScript(scrollScript, nil)
		if err != nil {
			return nil, err
		}
		time.Sleep(time.Duration(config.Crawler.ScreenshotSectionWait) * time.Second) // Pause to let page load

		// Take screenshot of the current view
		screenshot, err := (*wd).Screenshot()
		if err != nil {
			// Check if the error is due to an alert
			if strings.Contains(err.Error(), "unexpected alert open") {
				// Accept the alert and retry
				err2 := (*wd).AcceptAlert()
				if err2 != nil {
					return nil, err
				}
				screenshot, err = (*wd).Screenshot()
				if err != nil {
					return nil, err
				}
			} else {
				return nil, err
			}
		}

		screenshots = append(screenshots, screenshot)
	}
	return screenshots, nil
}

func stitchScreenshots(screenshots [][]byte, windowWidth, totalHeight int) (*image.RGBA, error) {
	finalImg := image.NewRGBA(image.Rect(0, 0, windowWidth, totalHeight))
	currentY := 0
	for i, screenshot := range screenshots {
		img, _, err := image.Decode(bytes.NewReader(screenshot))
		if err != nil {
			return nil, err
		}

		// If this is the last screenshot, we may need to adjust the y offset to avoid duplication
		if i == len(screenshots)-1 {
			// Calculate the remaining height to capture
			remainingHeight := totalHeight - currentY
			bounds := img.Bounds()
			imgHeight := bounds.Dy()

			// If the remaining height is less than the image height, adjust the bounds
			if remainingHeight < imgHeight {
				bounds = image.Rect(bounds.Min.X, bounds.Max.Y-remainingHeight, bounds.Max.X, bounds.Max.Y)
			}

			// Draw the remaining part of the image onto the final image
			currentY = drawRemainingImage(finalImg, img, bounds, currentY)
		} else {
			currentY = drawImage(finalImg, img, currentY)
		}
	}
	return finalImg, nil
}

func drawRemainingImage(finalImg *image.RGBA, img image.Image, bounds image.Rectangle, currentY int) int {
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			finalImg.Set(x, currentY, img.At(x, y))
		}
		currentY++
	}
	return currentY
}

func drawImage(finalImg *image.RGBA, img image.Image, currentY int) int {
	bounds := img.Bounds()
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			finalImg.Set(x, currentY, img.At(x, y))
		}
		currentY++
	}
	return currentY
}

func encodeImage(img *image.RGBA) ([]byte, error) {
	buffer := new(bytes.Buffer)
	err := png.Encode(buffer, img)
	if err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

// saveScreenshot is responsible for saving a screenshot to a file
func saveScreenshot(filename string, screenshot []byte) (string, error) {
	// Check if ImageStorageAPI is set
	if config.ImageStorageAPI.Host != "" {
		// Validate the ImageStorageAPI configuration
		if err := validateImageStorageAPIConfig(config); err != nil {
			return "", err
		}

		saveCfg := config.ImageStorageAPI

		// Determine storage method and call appropriate function
		switch config.ImageStorageAPI.Type {
		case cmn.HTTPStr:
			return writeDataViaHTTP(filename, screenshot, saveCfg)
		case "s3":
			return writeDataToToS3(filename, screenshot, saveCfg)
		// Add cases for other types if needed, e.g., shared volume, message queue, etc.
		default:
			return "", errors.New("unsupported storage type")
		}
	} else {
		// Fallback to local file saving
		return writeToFile(config.ImageStorageAPI.Path+"/"+filename, screenshot)
	}
}

// validateImageStorageAPIConfig validates the ImageStorageAPI configuration
func validateImageStorageAPIConfig(checkCfg cfg.Config) error {
	if checkCfg.ImageStorageAPI.Host == "" || checkCfg.ImageStorageAPI.Port == 0 {
		return errors.New("invalid ImageStorageAPI configuration: host and port must be set")
	}
	// Add additional validation as needed
	return nil
}

// saveScreenshotViaHTTP sends the screenshot to a remote API
func writeDataViaHTTP(filename string, data []byte, saveCfg cfg.FileStorageAPI) (string, error) {
	// Check if Host IP is allowed:
	if cmn.IsDisallowedIP(saveCfg.Host, 1) {
		return "", fmt.Errorf("host %s is not allowed", saveCfg.Host)
	}

	var protocol string
	if saveCfg.SSLMode == cmn.EnableStr {
		protocol = cmn.HTTPSStr
	} else {
		protocol = cmn.HTTPStr
	}

	// Construct the API endpoint URL
	apiURL := fmt.Sprintf(protocol+"://%s:%d/"+saveCfg.Path, saveCfg.Host, saveCfg.Port)

	// Prepare the request
	httpClient := &http.Client{
		Transport: cmn.SafeTransport(saveCfg.Timeout, saveCfg.SSLMode),
	}
	req, err := http.NewRequest("POST", apiURL, bytes.NewBuffer(data))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("Filename", filename)
	req.Header.Set("Authorization", "Bearer "+saveCfg.Token) // Assuming token-based auth

	// Send the request
	resp, err := httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close() //nolint:errcheck // Don't lint for error not checked, this is a defer statement

	// Check for a successful response
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("failed to save file, status code: %d", resp.StatusCode)
	}
	// Return the location of the saved file
	location := resp.Header.Get("Location")
	if location == "" {
		return "", errors.New("location header not found")
	}

	return location, nil
}

// writeToFile is responsible for writing data to a file
func writeToFile(filename string, data []byte) (string, error) {
	// Write data to a file
	err := writeDataToFile(filename, data)
	if err != nil {
		return "", err
	}

	return filename, nil
}

// writeDataToFile is responsible for writing data to a file
func writeDataToFile(filename string, data []byte) error {
	// open file using READ & WRITE permission
	file, err := os.OpenFile(filename, os.O_RDWR|os.O_CREATE, cmn.DefaultFilePerms) //nolint:gosec // filename and path here is provided by the admin
	if err != nil {
		return err
	}
	defer file.Close() //nolint:errcheck // Don't lint for error not checked, this is a defer statement

	// write data to file
	_, err = file.Write(data)
	if err != nil {
		return err
	}

	return nil
}

// writeDataToToS3 is responsible for saving a screenshot to an S3 bucket
func writeDataToToS3(filename string, data []byte, saveCfg cfg.FileStorageAPI) (string, error) {
	// saveScreenshotToS3 uses:
	// - config.ImageStorageAPI.Region as AWS region
	// - config.ImageStorageAPI.Token as AWS access key ID
	// - config.ImageStorageAPI.Secret as AWS secret access key
	// - config.ImageStorageAPI.Path as S3 bucket name
	// - filename as S3 object key

	if saveCfg.Region == "" {
		return "", fmt.Errorf("missing AWS region")
	}
	if saveCfg.Path == "" {
		return "", fmt.Errorf("missing S3 bucket (saveCfg.Path)")
	}
	if filename == "" {
		return "", fmt.Errorf("missing object key (filename)")
	}

	// Use a bounded context since we can’t accept ctx from the caller.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// Build config options. If Token/Secret are empty, fall back to default chain (env/IMDS/etc).
	opts := []func(*awscfg.LoadOptions) error{
		awscfg.WithRegion(saveCfg.Region),
	}
	if saveCfg.Token != "" && saveCfg.Secret != "" {
		opts = append(opts, awscfg.WithCredentialsProvider(
			credentials.NewStaticCredentialsProvider(saveCfg.Token, saveCfg.Secret, ""),
		))
	}

	awsCfg, err := awscfg.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		return "", fmt.Errorf("aws config: %w", err)
	}

	// Create S3 client (default AWS endpoint; if you later add Endpoint/UsePathStyle
	// to FileStorageAPI, you can pass an options func here without changing the signature).
	client := s3.NewFromConfig(awsCfg)

	// Best-effort content type and length
	ct := httpDetectContentType(data)

	_, err = client.PutObject(ctx, &s3.PutObjectInput{
		Bucket:        aws.String(saveCfg.Path),
		Key:           aws.String(filename),
		Body:          bytes.NewReader(data),
		ContentType:   aws.String(ct),
		ContentLength: aws.Int64(int64(len(data))),
		// Optional hardening (uncomment when needed):
		// ACL:                  types.ObjectCannedACLPrivate,
		// ServerSideEncryption: types.ServerSideEncryptionAwsKms,
		// SSEKMSKeyId:          aws.String("arn:aws:kms:..."),
	})
	if err != nil {
		return "", fmt.Errorf("s3 PutObject: %w", err)
	}

	// Keep the original return format (s3://…)
	return fmt.Sprintf("s3://%s/%s", saveCfg.Path, filename), nil
}

// httpDetectContentType uses net/http’s sniffer on up to 512 bytes.
func httpDetectContentType(b []byte) string {
	const sniff = 512
	if len(b) == 0 {
		return "application/octet-stream"
	}
	if len(b) > sniff {
		return http.DetectContentType(b[:sniff])
	}
	return http.DetectContentType(b)
}

func setReferrerHeader(wd *vdi.WebDriver, ctx *ProcessContext) {
	if wd == nil || *wd == nil {
		cmn.DebugMsg(cmn.DbgLvlError, "WebDriver is nil, cannot set referrer header.")
		return
	}

	srcConfig := ctx.srcCfg["crawling_config"]
	srcConfigMap, ok := srcConfig.(map[string]interface{})
	if !ok {
		cmn.DebugMsg(cmn.DbgLvlError, "srcConfig is not a map[string]interface{}, so I cannot extract the referrer URL")
		return
	}
	cmn.DebugMsg(cmn.DbgLvlDebug2, "crawl_config: %v", srcConfig)
	referrerURLInf := srcConfigMap["url_referrer"]
	if referrerURLInf != nil {
		referrerURL, ok := referrerURLInf.(string)
		if !ok {
			cmn.DebugMsg(cmn.DbgLvlError, "referrerURLInf is not a string: %v", referrerURLInf)
			return
		}
		if referrerURL != "" {
			err := vdi.EnableNetwork(*wd, getCDPDelay(ctx.config), nil)
			if err != nil {
				cmn.DebugMsg(cmn.DbgLvlError, "failed to enable Network domain: %v", err)
				return
			}
			err = vdi.SetExtraHTTPHeaders(*wd, getCDPDelay(ctx.config), map[string]interface{}{
				"referer": referrerURL,
			})
			if err != nil {
				cmn.DebugMsg(cmn.DbgLvlError, "failed to set referrer URL: %v", err)
				return
			}
		}
	}
}

func changeUserAgent(wd *vdi.WebDriver, ctx *ProcessContext) error {
	var err error

	// Shared selection mechanic with the connection-time path.
	// The historical fallback rule of this path is preserved
	// verbatim: only the "desktop" device class selects the desktop
	// fallback, anything else selects the mobile one. Rotation policy (when
	// this runs) is unchanged.
	selection := cmn.UADB.SelectUserAgent(
		ctx.config.Crawler.Platform, ctx.config.Crawler.BrowserPlatform,
		ctx.effectiveBrowserType(), ctx.config.Crawler.Platform != "desktop", rand.IntN)
	userAgent := selection.UserAgent
	if note := cmn.UserAgentCompatibilityNote(selection); note != "" {
		cmn.DebugMsg(cmn.DbgLvlDebug2, "[CDP] User-Agent note: %s", note)
	}
	ident := vdi.MapAdvertisedOSIdentity(selection.ResolvedOS, ctx.config.Crawler.Platform == "mobile")
	chromeMajor, _ := vdi.ChromeMajorVersion(userAgent)
	brands := vdi.ClientHintBrandsFor(selection.Product, chromeMajor, cmn.ProductMajorVersion(userAgent, selection.Product))
	details := vdi.NewClientHintsDetails(userAgent, selection.Product, ident)

	// Check if the browser is Chrome and CDP is available
	if ctx.effectiveBrowserType() == "chrome" || ctx.effectiveBrowserType() == "chromium" {
		// Try with changeUserAgentCDP
		err := changeUserAgentCDP(ctx, userAgent, ident, brands, details)
		if err != nil {
			// Enable the Network domain
			_ = vdi.EnableNetwork(*wd, getCDPDelay(ctx.config), nil)
			// Set the User-Agent using CDP
			err = vdi.SetUserAgentOverrideWithMetadata(*wd, getCDPDelay(ctx.config), userAgent, ident, brands, details)
			if err == nil {
				cmn.DebugMsg(cmn.DbgLvlDebug3, "[CDP] UserAgent changed via CDP to: %s", userAgent)
				//return nil
			} else {
				cmn.DebugMsg(cmn.DbgLvlError, "[CDP] Failed to change UserAgent using CDP: %v", err)
			}
		}
	}

	// Fallback: Override userAgent using JavaScript injection, with safe
	// string encoding (raw single-quote interpolation broke on UA
	// text containing quotes, backslashes, or non-ASCII).
	js := fmt.Sprintf(`
		Object.defineProperty(navigator, 'userAgent', {
			get: function() { return %s; }
		});
	`, cmn.JSStringLiteral(userAgent))

	_, err = (*wd).ExecuteScript(js, nil)
	if err != nil {
		return fmt.Errorf("failed to dynamically change User-Agent: %v", err)
	}

	// Replace the session's new-document identity script with the current
	// selection (review finding 2): changeUserAgent runs before navigation,
	// so the upcoming documents must evaluate UA B, not the connection-time
	// script. On CDP-capable browsers a replacement failure propagates
	// (follow-up finding 1): setupBrowser logs it explicitly, the tracked
	// previous script stays registered for a later retry, and a dead session
	// reaches the existing invalid-session recovery. Firefox has no CDP
	// bridge (and therefore no registered script to go stale), so the
	// refresh stays best-effort there. Rotation policy and navigation flow
	// are otherwise unchanged.
	if rerr := vdi.RefreshIdentityScript(*wd, getCDPDelay(ctx.config), userAgent, ident, brands, details); rerr != nil {
		if ctx.effectiveBrowserType() == "chrome" || ctx.effectiveBrowserType() == "chromium" {
			return fmt.Errorf("refreshing identity script: %w", rerr)
		}
		cmn.DebugMsg(cmn.DbgLvlDebug2, "[CDP] refreshing identity script (best-effort): %v", rerr)
	}

	cmn.DebugMsg(cmn.DbgLvlDebug3, "UserAgent changed via JavaScript to: %s", userAgent)
	return nil
}

// changeUserAgentCDP modifies the User-Agent using CDP via Selenium bridge.
// ident/brands derive from the same selection event as userAgent so
// protocol metadata agrees with the advertised identity.
func changeUserAgentCDP(pctx *ProcessContext, userAgent string, ident vdi.OSIdentity, brands []vdi.ClientHintBrand, details vdi.ClientHintsDetails) error {
	if pctx == nil || pctx.wd == nil {
		return fmt.Errorf("invalid process context or webdriver")
	}

	err := vdi.EnableNetwork(pctx.wd, getCDPDelay(pctx.config), nil)
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlDebug2, "[CDP] failed to enable Network domain via Selenium CDP bridge: %v", err)
		return err
	}

	err = vdi.SetUserAgentOverrideWithMetadata(pctx.wd, getCDPDelay(pctx.config), userAgent, ident, brands, details)
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlDebug2, "[CDP] failed to change User-Agent using Selenium CDP bridge: %v", err)
		return err
	}

	cmn.DebugMsg(cmn.DbgLvlDebug2, "[CDP] Successfully changed UserAgent to: '%s', using Selenium CDP bridge", userAgent)
	return nil
}

func blockCDPURLs(wd vdi.WebDriver, ctx *ProcessContext) error {
	// Enable the Network domain first.
	if err := vdi.EnableNetwork(wd, getCDPDelay(ctx.config), nil); err != nil {
		return fmt.Errorf("failed to enable Network domain: %w", err)
	}

	// DIAGNOSTIC:
	// Explicitly clear any URL blocking state already associated with
	// this Chromium/CDP target before applying the CROWler configuration.
	_, err := vdi.ExecuteCDPCommand(
		wd,
		getCDPDelay(ctx.config),
		"Network.setBlockedURLs",
		map[string]interface{}{
			"urls":        []string{},
			"urlPatterns": []interface{}{},
		},
	)
	if err != nil {
		return fmt.Errorf("failed to clear blocked URLs: %w", err)
	}

	patterns := make([]string, 0)
	for _, pattern := range ctx.userURLBlockPatterns {
		pattern = strings.TrimSpace(pattern)
		if pattern != "" {
			patterns = append(patterns, pattern)
		}
	}

	if len(patterns) == 0 {
		return nil
	}

	cmn.DebugMsg(
		cmn.DbgLvlDebug2,
		"[DEBUG-CDP-BLOCK] target block patterns: %#v",
		patterns,
	)

	// Then: set the blocked URL patterns
	err = vdi.SetBlockedURLs(wd, getCDPDelay(ctx.config), patterns)
	if err != nil {
		return fmt.Errorf("failed to set blocked URLs: %w", err)
	}

	return nil
}

func getCookies(ctx *ProcessContext, wd *vdi.WebDriver) error {
	if ctx.VDIReturned {
		// If the VDI session is returned, stop the process
		return nil
	}
	if err := ctx.requireSessionCommand(); err != nil {
		return err
	}
	if wd == nil || *wd == nil {
		return errors.New("WebDriver is nil, cannot get cookies")
	}

	// Get the cookies
	cookies, err := (*wd).GetCookies()
	if err != nil {
		return fmt.Errorf("failed to get cookies: %v", err)
	}

	// Add new cookies to the context
	for _, cookie := range cookies {
		if ctx.CollectedCookies == nil {
			// SOmething must have close the session here
			break
		}
		ctx.CollectedCookies[cookie.Name] = cookie.Value
	}

	return nil
}

func (ctx *ProcessContext) tryAlternativeLinksLocked(
	wid string,
	origErr error,
) (vdi.WebDriver, string, error) {
	if err := ctx.checkCrawlFence(); err != nil {
		return nil, "", err
	}
	if err := ctx.requireSessionCommand(); err != nil {
		return nil, "", err
	}

	wd := ctx.wd
	docType := ""
	err := origErr

	srcCfg := ctx.srcCfg["crawling_config"]
	crawlingConfig, ok := srcCfg.(map[string]interface{})
	if !ok {
		return wd, docType, err
	}

	urlPatterns, ok := crawlingConfig["alternative_links"]
	if !ok {
		return wd, docType, err
	}

	patterns, ok := urlPatterns.([]interface{})
	if !ok {
		return wd, docType, err
	}

	for _, p := range patterns {
		patternStr, ok := p.(string)
		if !ok || patternStr == "" {
			continue
		}

		if ctx.hasVisitedLinkMatching(patternStr) {
			continue
		}

		// Alternative links are independent candidates: each must be
		// admitted by the acquired policy on its own.
		if allowed, reason := ctx.robotsDecision(patternStr); !allowed {
			cmn.DebugMsg(cmn.DbgLvlDebug2,
				"[DEBUG-Worker] %s: skipping alternative link %s: %s", wid, patternStr, reason)
			continue
		}

		cmn.DebugMsg(cmn.DbgLvlDebug, "[DEBUG-Worker] %s: Trying alternative link: %s", wid, patternStr)

		var newWD vdi.WebDriver
		newWD, docType, err = getURLContent(patternStr, ctx.wd, -1, ctx, wid, urlPurposePage)
		if err == nil {
			// Keep ctx.wd in sync if getURLContent returns a replacement driver
			ctx.wd = newWD
			return newWD, docType, nil
		}
	}

	return wd, docType, err
}

func (ctx *ProcessContext) crawlInitialURLVDI(wid string) (*PageInfo, string, string, []LinkItem, error) {
	ctx.getURLMutex.Lock()
	defer ctx.getURLMutex.Unlock()
	if err := ctx.checkCrawlFence(); err != nil {
		return nil, "", "", nil, err
	}
	if err := ctx.requireSessionCommand(); err != nil {
		return nil, "", "", nil, err
	}

	// Opt-in robots policy: acquire it through the already leased VDI before
	// any target navigation. The seed URL itself is admitted by the shared
	// navigation guard; a denial then flows through the existing
	// alternative-links fallback, where each candidate is checked on its own.
	if err := ctx.ensureRobotsPolicy(wid); err != nil {
		ctx.updateSourceState(err)
		return nil, "", "", nil, err
	}

	cmn.DebugMsg(cmn.DbgLvlDebug, "[DEBUG-Worker] %s: Crawling Source: %d", wid, ctx.source.ID)
	cmn.DebugMsg(cmn.DbgLvlDebug, "[DEBUG-Worker] %s: Crawling URL: %s", wid, ctx.source.URL)

	pageSource, docType, err := getURLContent(ctx.source.URL, ctx.wd, -1, ctx, wid, urlPurposePage)
	if err != nil {
		// try alternative links (still under the mutex, since it uses ctx.wd)
		pageSource, docType, err = ctx.tryAlternativeLinksLocked(wid, err)
		if err != nil {
			ctx.updateSourceState(err)
			return nil, "", "", nil, err
		}
	}

	if ctx.RefreshCrawlingTimer != nil {
		ctx.RefreshCrawlingTimer()
	}
	_ = vdi.Refresh(ctx)

	url, err := ctx.wd.CurrentURL()
	if err != nil {
		ctx.updateSourceState(err)
		return nil, "", "", nil, err
	}

	pageInfo, currentURL, htmlContent, err := collectLoadedWebPage(ctx, pageSource, url, docType)
	if err != nil {
		ctx.updateSourceState(err)
		return pageInfo, currentURL, htmlContent, nil, err
	}
	pageInfo.HTTPInfo = ctx.hi
	pageInfo.NetInfo = ctx.ni

	// Initial links are extracted from the document the browser actually
	// loaded. The stored source URL remains authoritative provenance; the
	// containing document used for relative resolution is the effective URL.
	initialLinks := extractLinks(ctx, htmlContent, currentURL)

	// Delay after full page collection
	if ctx.config.Crawler.Delay != "0" {
		delay := exi.GetFloat(ctx.config.Crawler.Delay)
		totalDelay, _ := vdiSleep(ctx, delay)
		ctx.Status.SetLastDelay(totalDelay.Seconds())
	}

	return pageInfo, currentURL, htmlContent, initialLinks, nil
}

// CrawlInitialURL is responsible for crawling the initial URL of a Source
func (ctx *ProcessContext) CrawlInitialURL(_ vdi.SeleniumInstance) (vdi.WebDriver, string, []LinkItem, error) {
	wid := ctx.GetContextID() + "_0"

	pageInfo, url, htmlContent, initialLinks, err := ctx.crawlInitialURLVDI(wid)
	if err != nil {
		return ctx.wd, htmlContent, initialLinks, err
	}
	if pageInfo == nil {
		return ctx.wd, htmlContent, initialLinks, nil
	}

	// Index outside mutex. The page is indexed under the document the browser
	// actually reached; ctx.source.URL remains the authoritative source row.
	cmn.DebugMsg(cmn.DbgLvlDebug3, "[DEBUG-Worker] %s: Indexing page for URL: %s", wid, url)
	pageInfo.URL = url
	ctx.fpIdx, err = ctx.IndexPage(pageInfo)
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "indexing page: %v", err)
		ctx.updateSourceState(err)
		if ctx.sourceCrawl != nil {
			// A fenced crawl must not report completion when its initial page
			// was not indexed.
			return ctx.wd, htmlContent, initialLinks, err
		}
	}

	// visitedLinks update (atomic with in-flight admission release)
	ctx.markVisitedLink(url)
	ctx.Status.TotalPages.Add(1)

	resetPageInfo(pageInfo)

	return ctx.wd, htmlContent, initialLinks, nil
}

func collectLoadedWebPage(ctx *ProcessContext, wd vdi.WebDriver, pageURL string, docType string) (*PageInfo, string, string, error) {
	if err := ctx.checkCrawlFence(); err != nil {
		return nil, "", "", err
	}
	if err := ctx.requireSessionCommand(); err != nil {
		return nil, "", "", err
	}
	currentURL, _ := ctx.wd.CurrentURL()

	pageInfo := &PageInfo{}
	pageInfo.DocumentOutcome = ctx.currentDocumentOutcomeSnapshot()
	beginPageCrowlerMeta(ctx)
	defer attachCurrentCrowlerMeta(ctx, pageInfo)

	detectCtx := detect.DContext{
		CtxID:        ctx.GetContextID(),
		RuntimeScope: runtimeScope(ctx),
		TargetURL:    currentURL,
		ResponseBody: nil,
		Header:       nil,
		HSSLInfo:     nil,
		WD:           &ctx.wd,
		RE:           ctx.re,
		Config:       &ctx.config,
	}
	if ctx.RefreshCrawlingTimer != nil {
		ctx.RefreshCrawlingTimer()
	}
	_ = vdi.Refresh(ctx)

	if detectedTech := detect.DetectTechnologies(&detectCtx); detectedTech != nil {
		pageInfo.DetectedTech = *detectedTech
		addDetectionProducedByRules(currentCrowlerMeta(ctx), ctx.re, ctx.GetContextID(), runtimeScope(ctx), *detectedTech)
		publishDetectionResults(ctx, currentURL, detectedTech)
	}
	if ctx.RefreshCrawlingTimer != nil {
		ctx.RefreshCrawlingTimer()
	}
	_ = vdi.Refresh(ctx)

	// If enabled in the configuration, collect XHR/Fetch requests made by the page
	if ctx.config.Crawler.CollectXHR {
		// Sleep 500 ms to allow any pending XHR requests to complete before collecting them
		time.Sleep(500 * time.Millisecond)
		collectXHR(ctx, pageInfo)
	}
	if ctx.RefreshCrawlingTimer != nil {
		ctx.RefreshCrawlingTimer()
	}
	_ = vdi.Refresh(ctx)
	_ = StopJavaScriptFetches(&ctx.wd) // Stop any ongoing JavaScript fetches to avoid unnecessary network activity

	// Collect page information such as title, meta tags, and other relevant data
	if err := extractPageInfo(&wd, ctx, docType, pageInfo); err != nil {
		var pageErr *PageFailureError
		if strings.Contains(err.Error(), errCriticalError) || errors.As(err, &pageErr) {
			return pageInfo, currentURL, "", err
		}
		cmn.DebugMsg(cmn.DbgLvlError, errWExtractingPageInfo, ctx.GetContextID(), err)
	}
	if ctx.RefreshCrawlingTimer != nil {
		ctx.RefreshCrawlingTimer()
	}
	_ = vdi.Refresh(ctx)

	pageInfo.sourceID = ctx.source.ID
	pageInfo.Links = append(pageInfo.Links, extractLinks(ctx, pageInfo.HTML, currentURL)...)
	if ctx.RefreshCrawlingTimer != nil {
		ctx.RefreshCrawlingTimer()
	}
	_ = vdi.Refresh(ctx)

	pageInfo.Keywords = extractKeywords(*pageInfo)
	if ctx.RefreshCrawlingTimer != nil {
		ctx.RefreshCrawlingTimer()
	}
	_ = vdi.Refresh(ctx)

	if ctx.config.Crawler.CollectPerfMetrics {
		collectNavigationMetrics(&ctx.wd, pageInfo)
	}
	if ctx.RefreshCrawlingTimer != nil {
		ctx.RefreshCrawlingTimer()
	}
	_ = vdi.Refresh(ctx)

	collectPageLogsIfEnabled(ctx, pageInfo)
	if ctx.RefreshCrawlingTimer != nil {
		ctx.RefreshCrawlingTimer()
	}
	_ = vdi.Refresh(ctx)

	htmlContent := pageInfo.HTML

	if !ctx.config.Crawler.CollectHTML {
		pageInfo.HTML = ""
	}

	if !ctx.config.Crawler.CollectContent {
		pageInfo.BodyText = ""
	}

	_ = pageURL

	return pageInfo, currentURL, htmlContent, nil
}

func logNavigationFailures(ctx *ProcessContext) {
	logs, ok := ctx.performanceLogSnapshot()
	if !ok {
		cmn.DebugMsg(
			cmn.DbgLvlError,
			"[NAV-FAIL] unable to retrieve performance log",
		)
		return
	}

	type loadingFailedEvent struct {
		Message struct {
			Method string `json:"method"`
			Params struct {
				RequestID     string `json:"requestId"`
				Type          string `json:"type"`
				ErrorText     string `json:"errorText"`
				BlockedReason string `json:"blockedReason"`
				Canceled      bool   `json:"canceled"`
			} `json:"params"`
		} `json:"message"`
	}

	for _, entry := range logs {
		var event loadingFailedEvent

		if err := json.Unmarshal([]byte(entry.Message), &event); err != nil {
			continue
		}

		if event.Message.Method != "Network.loadingFailed" {
			continue
		}

		cmn.DebugMsg(
			cmn.DbgLvlError,
			"[NAV-FAIL] requestID=%s type=%s error=%s blockedReason=%s canceled=%v",
			event.Message.Params.RequestID,
			event.Message.Params.Type,
			event.Message.Params.ErrorText,
			event.Message.Params.BlockedReason,
			event.Message.Params.Canceled,
		)
	}
}

// getURLContent is responsible for retrieving the HTML content of a page
// from Selenium and returning it as a vdi.WebDriver object. purpose selects
// ordinary page processing or the robots.txt policy resource, which reuses
// this lifecycle but stops before page-only work.
func getURLContent(url string, wd vdi.WebDriver, level int, ctx *ProcessContext, id string, purpose urlLoadPurpose) (vdi.WebDriver, string, error) {
	if ctx == nil {
		return nil, "", errors.New("ProcessContext is nil")
	}
	if purpose == urlPurposeRobotsPolicy {
		ctx.suppressNavigationFailureEvents.Add(1)
		defer ctx.suppressNavigationFailureEvents.Add(-1)
	}
	if err := ctx.checkCrawlFence(); err != nil {
		return wd, "", err
	}
	if err := ctx.requireSessionCommand(); err != nil {
		return wd, "", err
	}
	//ctx.accessVDIMutex.Lock() // Allow 1 worker per session	at the time
	//defer ctx.accessVDIMutex.Unlock()

	// Refresh Crawler Instance work timeout
	if ctx.RefreshCrawlingTimer != nil {
		ctx.RefreshCrawlingTimer()
	}

	// Check if the URL is empty
	url = strings.TrimSpace(url)
	if url == "" {
		return nil, "", errors.New("URL is empty")
	}

	// Check if the vdi.WebDriver is still alive
	if wd == nil {
		return nil, "", errors.New("WebDriver is nil")
	}
	if ctx.VDIReturned {
		// If the VDI session is returned, return the WebDriver
		return wd, "", nil
	}

	// Crawl-target admission. The worker routinely checks this before
	// queueing, but direct callers (parent-page navigation, alternative
	// links, human/right-click helpers) also reach this function, so the
	// policy is enforced here as well. Policy evaluation is local. A
	// returned VDI keeps its historical shutdown short-circuit above.
	if purpose == urlPurposePage && ctx.robotsCheckingEnabled() {
		if allowed, reason := ctx.robotsDecision(url); !allowed {
			cmn.DebugMsg(cmn.DbgLvlWarn,
				"[DEBUG-Worker] %s: refusing target %s before navigation: %s", id, url, reason)
			return nil, "", fmt.Errorf("%w: %s (%s)", errRobotsDisallowed, url, reason)
		}
	}

	// Define page load timeout (this is to ensure the VDI's Selenium doesn't gets stuck)
	const getPageTimeout = 45 * time.Second

	// Let's start preparing for a fetch:

	var err error
	// Get the page and process the interval
	maxRetries := 5 // Default retries on redirect
	cfgSource := ctx.srcCfg["crawling_config"]
	cfgSourceMap, ok := cfgSource.(map[string]interface{})
	if ok {
		if val, exists := cfgSourceMap["retries_on_redirect"]; exists {
			maxRetries = int(val.(float64))
		}
	}

	// Check again if something has returned the session while we were waiting
	if ctx.VDIReturned {
		// If the VDI session is returned, return the WebDriver
		return wd, "", nil
	}

	// Check if we have a sessionID in the VDI
	sid := strings.TrimSpace(wd.SessionID())
	if sid == "" {
		// We need to reconnect to the VDI
		err = ctx.ConnectToVDI((*ctx).SelInstance)
		wd = ctx.wd
		if err != nil {
			return nil, "", fmt.Errorf("[critical] failed to connect to VDI: %v", err)
		}
	}

	// Reset cookies if needed
	if (ctx.config.Crawler.ResetCookiesPolicy == "on_start") && (level == -1) {
		// Reset cookies only on the first URL
		_ = ResetSiteSession(ctx)
	}
	if (ctx.config.Crawler.ResetCookiesPolicy == optCookiesOnReq) ||
		(ctx.config.Crawler.ResetCookiesPolicy == cmn.AlwaysStr) {
		// Reset cookies on each request
		_ = ResetSiteSession(ctx)
	}

	// Tracking validation retries (if any)
	validationRetryBudget := make(map[string]int)
	ctx.Status.LastRetry.Store(0)
	ctx.clearPerformanceLogs() // Clear performance logs before navigation
	documentAccepted := false
	for retries := 0; retries <= maxRetries; retries++ {
		if err := ctx.requireSessionCommand(); err != nil {
			return nil, "", err
		}
		if ctx.VDIReturned {
			// If the VDI session is returned, return the WebDriver
			return wd, "", nil
		}
		if purpose == urlPurposeRobotsPolicy {
			// A policy resource must stop promptly on shutdown or fence loss
			// instead of finishing its retry budget.
			if err := ctx.checkCrawlFence(); err != nil {
				return nil, "", err
			}
		}

		// Reset the VDI session for a clean browser with new User-Agent
		// (policy decision preserved verbatim, see resetSessionForUserAgent).
		if resetSessionForUserAgent(ctx.config.Crawler.ChangeUserAgent) {
			err = cleanUpBrowser(wd) // Clear everything before resetting the VDI session
			if err != nil {
				// Let's check if session ID is invalid, if so we need to create a new one
				if isWebDriverSessionUnavailable(err) {
					cmn.DebugMsg(cmn.DbgLvlDebug, "[DEBUG-Worker] %s: WebDriver session not found during cleanup, creating a new one...", id)
					err = ctx.ConnectToVDI((*ctx).SelInstance)
					wd = ctx.wd
					if err != nil {
						return nil, "", fmt.Errorf("[critical] failed to create a new WebDriver session: %v", err)
					}
				}
			}

			browserType := 0
			if ctx.config.Crawler.Platform == optBrowsingMobile {
				browserType = 1
			}

			err = vdi.ResetVDI(ctx, browserType) // 0 = desktop; use 1 for mobile if needed
			if ctx.RefreshCrawlingTimer != nil {
				ctx.RefreshCrawlingTimer()
			}
			if err != nil {
				return nil, "", fmt.Errorf("failed to reset VDI session: %v", err)
			}
			wd = *ctx.GetWebDriver()
			if wd == nil {
				return nil, "", errors.New("WebDriver is nil after reset")
			}
		} else {
			// check if webdriver session is still good, if not open a new one
			_, err = wd.CurrentURL()
			if err != nil {
				if isWebDriverSessionUnavailable(err) {
					// If the session is not found, create a new one
					cmn.DebugMsg(cmn.DbgLvlDebug, "[DEBUG-Worker] %s: WebDriver session not found, creating a new one...", id)
					err = ctx.ConnectToVDI((*ctx).SelInstance)
					wd = ctx.wd
					if err != nil {
						return nil, "", fmt.Errorf("[critical] failed to create a new WebDriver session: %v", err)
					}
				}
			}
		}

		// Setup the Browser before requesting a page. A setup failure means
		// the camouflage identity is not safely configured: never navigate
		// on this attempt. Retry through the existing loop (which recreates
		// dead sessions via the paths above); on exhaustion return an
		// explicit error instead of falling through to post-navigation
		// processing with a partially configured identity.
		if serr := setupBrowserForPurpose(wd, ctx, purpose); serr != nil {
			cmn.DebugMsg(cmn.DbgLvlError, "[DEBUG-Worker] %s: browser setup failed for %s: %v", id, url, serr)
			if errors.Is(serr, browser.ErrNavigationUncertain) {
				ctx.quarantineUncertainNavigation("browser setup outcome uncertain", serr)
				return nil, "", ctx.pageFailure(FailureBrowserSetup, "browser_setup", url, "", retries, "", serr)
			}
			if retries >= maxRetries {
				return nil, "", ctx.pageFailure(FailureBrowserSetup, "browser_setup", url, "", maxRetries, "", serr)
			}
			cmn.DebugMsg(cmn.DbgLvlDebug3, "[DEBUG-Worker] %s: Retrying browser setup for %s (%d/%d)", id, url, retries+1, maxRetries)
			continue
		}

		// Set the HTTP referer if we are on the first URL
		if level == -1 {
			setReferrerHeader(&wd, ctx)
		}

		// Navigate to a page and interact with elements.
		if ctx.RefreshCrawlingTimer != nil {
			ctx.RefreshCrawlingTimer()
		}

		ctx.Status.LastRetry.Add(1) // Increment the report retry count
		// Start a clean navigation evidence boundary after all setup and
		// optional warm-up work, so the outcome belongs to the target document.
		ctx.beginPageNavigationEvidence()
		if navErr := getWithTimeout(ctx.crawlContext(), &wd, url, getPageTimeout); navErr != nil {
			ctx.captureFailedNavigationOutcome(url, navErr, purpose)
			if errors.Is(navErr, browser.ErrNavigationUncertain) {
				// The outstanding Get cannot be cancelled or proven complete.
				// Do not issue another browser command (including log
				// ingestion) on this session; quarantine it and retain the
				// completion handle for bounded pool recovery.
				ctx.quarantineUncertainNavigation("navigation outcome uncertain", navErr)
				wrapped := fmt.Errorf("%s navigation outcome uncertain for %s: %w", errCriticalError, url, navErr)
				return nil, "", ctx.pageFailure(FailureNavigationUncertain, "navigation", url, "", retries, "", wrapped)
			}
			// Log Navigation error first:
			logNavigationFailures(ctx)
			// Determine what to do next:
			if isWebDriverSessionUnavailable(navErr) {
				// If the session is not found, create a new one
				cmn.DebugMsg(cmn.DbgLvlDebug, "[DEBUG-Worker] %s: WebDriver session not found, creating a new one...", id)
				reconnectErr := ctx.ConnectToVDI((*ctx).SelInstance)
				wd = ctx.wd
				if reconnectErr != nil {
					details := map[string]any{
						"source":  "crawler",
						"url":     url,
						"message": fmt.Sprintf("failed to create a new WebDriver session: %v", reconnectErr),
					}
					e := cdb.Event{
						Action:    "new",
						SourceID:  ctx.source.ID,
						Type:      "vdi_failed_to_get_url",
						Severity:  ctx.source.Priority,
						ExpiresAt: time.Now().Add(2 * time.Minute).Format(time.RFC3339),
						Details:   details,
					}
					if ctx.db != nil {
						_, _ = cdb.CreateEventWithRetries(ctx.db, e)
					}
					return nil, "", ctx.pageFailure(FailureBrowserSetup, "session_recovery", url, "", retries, "", fmt.Errorf("[critical] failed to create a new WebDriver session: %w", reconnectErr))
				}
				// Setup the Browser before requesting a page. A setup failure
				// after session recreation is terminal for this attempt:
				// never navigate on a partially configured identity.
				if serr := setupBrowserForPurpose(wd, ctx, purpose); serr != nil {
					if errors.Is(serr, browser.ErrNavigationUncertain) {
						ctx.quarantineUncertainNavigation("browser setup outcome uncertain", serr)
						return nil, "", ctx.pageFailure(FailureBrowserSetup, "session_recovery", url, "", retries, "", serr)
					}
					return nil, "", ctx.pageFailure(FailureBrowserSetup, "session_recovery", url, "", retries, "", fmt.Errorf("[critical] failed browser setup after session recreation: %w", serr))
				}
				// Set the HTTP referer if we are on the first URL
				if level == -1 {
					setReferrerHeader(&wd, ctx)
				}
				// Retry navigating to the page
				retryNavErr := getWithTimeout(ctx.crawlContext(), &wd, url, getPageTimeout)
				if retryNavErr != nil {
					ctx.captureFailedNavigationOutcome(url, retryNavErr, purpose)
					if errors.Is(retryNavErr, browser.ErrNavigationUncertain) {
						ctx.quarantineUncertainNavigation("navigation outcome uncertain", retryNavErr)
						wrapped := fmt.Errorf("%s navigation outcome uncertain for %s: %w", errCriticalError, url, retryNavErr)
						return nil, "", ctx.pageFailure(FailureNavigationUncertain, "navigation_retry", url, "", retries, "", wrapped)
					}
					details := map[string]any{
						"source":  "crawler",
						"url":     url,
						"message": fmt.Sprintf("failed to navigate to %s: %v", url, retryNavErr),
					}
					e := cdb.Event{
						Action:    "new",
						SourceID:  ctx.source.ID,
						Type:      "vdi_failed_to_get_url",
						Severity:  ctx.source.Priority,
						ExpiresAt: time.Now().Add(2 * time.Minute).Format(time.RFC3339),
						Details:   details,
					}
					if ctx.db != nil {
						_, _ = cdb.CreateEventWithRetries(ctx.db, e)
					}
					return nil, "", ctx.pageFailure(FailureNavigation, "navigation_retry", url, "", retries, "", fmt.Errorf("failed to navigate after session recovery: %w", retryNavErr))
				}
			} else {
				details := map[string]any{
					"source":  "crawler",
					"url":     url,
					"message": fmt.Sprintf("failed to navigate to %s: %v", url, navErr),
				}
				e := cdb.Event{
					Action:    "new",
					SourceID:  ctx.source.ID,
					Type:      "vdi_failed_to_get_url",
					Severity:  ctx.source.Priority,
					ExpiresAt: time.Now().Add(2 * time.Minute).Format(time.RFC3339),
					Details:   details,
				}
				if ctx.db != nil {
					_, _ = cdb.CreateEventWithRetries(ctx.db, e)
				}
				return nil, "", ctx.pageFailure(FailureNavigation, "navigation", url, "", retries, "", navErr)
			}
		}
		// Add XHR Hook (before any action is made, but after the page has been requested)
		if ctx.config.Crawler.CollectXHR && purpose != urlPurposeRobotsPolicy {
			err = addXHRHook(&wd)
			if err != nil {
				cmn.DebugMsg(cmn.DbgLvlError, "[DEBUG-Worker] %s: Failed to add XHR hook: %v", id, err)
			}
		}

		// Wait for Page to Load
		interval := exi.GetFloat(ctx.config.Crawler.Interval)
		if interval <= 0 {
			interval = 3
		}
		var totalInterval time.Duration
		if level > 0 {
			totalInterval, _ = vdiSleep(ctx, interval) // Pause to let page load
		} else {
			totalInterval, _ = vdiSleep(ctx, (interval + 5)) // Pause to let Home page load
		}
		ctx.Status.SetLastWait(totalInterval.Seconds())
		if err := ctx.checkCrawlFence(); err != nil {
			return nil, "", err
		}
		if err := ctx.requireSessionCommand(); err != nil {
			return nil, "", err
		}

		// Check if we are on the right URL
		currentURL, err := wd.CurrentURL()
		if err != nil {
			return nil, "", ctx.pageFailure(FailureNavigation, "current_url", url, "", retries, "", fmt.Errorf("failed to get current URL after navigation: %w", err))
		}

		if purpose == urlPurposeRobotsPolicy {
			// A policy resource stops here: no redirect acceptance, unwanted
			// URL retry, load validation, Action Rules, cookies reporting or
			// page collection. The status and body are captured from the
			// network events of this same navigation.
			ctx.captureRobotsPolicyDocument(url)
			if ctx.RefreshCrawlingTimer != nil {
				ctx.RefreshCrawlingTimer()
			}
			return wd, "", nil
		}

		// Establish the bounded navigation outcome before any policy refusal
		// so a refused or error document remains distinguishable from a
		// successful collection. Inspect the live document URL too: Chrome
		// can report the requested URL from CurrentURL() while the committed
		// document is a browser-generated error page.
		if navErr := ctx.validateNavigatedDocument(url, currentURL, purpose, retries); navErr != nil {
			return nil, "", navErr
		}

		// Source-scoped redirect acceptance. The browser always follows the
		// HTTP redirect itself, so a forbidden redirect is detected here and
		// refused instead of being indexed as the requested page.
		if redirectNotPermitted(url, currentURL, ctx.redirectsFollowingPermitted()) {
			cmn.DebugMsg(cmn.DbgLvlDebug2, "[DEBUG-Worker] %s: Redirect not permitted for source: requested '%s' landed on '%s'", id, url, currentURL)
			if retries >= maxRetries {
				cause := fmt.Errorf("redirect not permitted: %s landed on %s after %d retries", url, currentURL, maxRetries)
				return nil, "", ctx.pageFailure(FailureForbiddenRedirect, "redirect_acceptance", url, currentURL, maxRetries, "", cause)
			}
			cmn.DebugMsg(cmn.DbgLvlDebug3, "[DEBUG-Worker] %s: Retrying navigation to %s (%d/%d)", id, url, retries+1, maxRetries)
			continue
		}
		gotRedirectedToUURL := false
		unwantedPattern := ""
		if ctx.compiledUURLs != nil {
			cmn.DebugMsg(cmn.DbgLvlDebug3, "[DEBUG-Worker] %s: Checking for unwanted URLs (%d patterns) for URL: '%s'", id, len(ctx.compiledUURLs), currentURL)
			for pattern, UURL := range ctx.compiledUURLs {
				if UURL.MatchString(currentURL) {
					gotRedirectedToUURL = true
					unwantedPattern = pattern
					break
				}
			}
		}
		if gotRedirectedToUURL {
			cmn.DebugMsg(cmn.DbgLvlDebug3, "[DEBUG-Worker] %s: Unwanted redirect detected: %s != %s (pattern=%s)", id, currentURL, url, unwantedPattern)
			if retries >= maxRetries {
				cause := fmt.Errorf("unwanted URL redirect: %s matched %q", currentURL, unwantedPattern)
				return nil, "", ctx.pageFailure(FailureUnwantedURL, "redirect_acceptance", url, currentURL, maxRetries, unwantedPattern, cause)
			}
			cmn.DebugMsg(cmn.DbgLvlDebug3, "[DEBUG-Worker] %s: Retrying navigation to %s (%d/%d)", id, url, retries+1, maxRetries)
			continue
		}
		// Opt-in final-document scope acceptance. A browser-managed redirect
		// may have landed outside the source's restriction/url_patterns even
		// though the requested URL was admitted. This is an acceptance check,
		// not pre-request interception: the browser has already made the
		// request. The default remains disabled for compatibility.
		if purpose == urlPurposePage && !ctx.finalURLAllowed(url, currentURL) {
			cmn.DebugMsg(cmn.DbgLvlWarn,
				"[DEBUG-Worker] %s: refusing final document %s: outside source scope", id, currentURL)
			return nil, "", ctx.pageFailure(FailureFinalURLScope, "final_url_scope", url, currentURL, retries, "", finalURLScopeError(url, currentURL))
		}

		// A browser-managed redirect may have landed on a target the acquired
		// policy denies. Reject the final document before load validation,
		// Action Rules, detection or indexing. This is an acceptance check,
		// not pre-request interception.
		if ctx.robotsCheckingEnabled() {
			if allowed, reason := ctx.robotsDecision(currentURL); !allowed {
				cmn.DebugMsg(cmn.DbgLvlWarn,
					"[DEBUG-Worker] %s: refusing final document %s: %s", id, currentURL, reason)
				return nil, "", fmt.Errorf("%w: final document %s (%s)", errRobotsDisallowed, currentURL, reason)
			}
		}

		// We are on an allowed URL. Run page-load validation here.
		status, valErr := ApplyLoadValidation(ctx, &wd, level)
		ctx.setCurrentDocumentValidation(status)
		if valErr != nil {
			return nil, "", ctx.pageFailure(FailureValidationEvaluation, "load_validation", url, currentURL, retries, status.RetryKey, valErr)
		}
		if status.Valid && status.Reason != "" {
			cmn.DebugMsg(cmn.DbgLvlWarn, "[DEBUG-Worker] %s: load validation accepted %s: %s", id, url, status.Reason)
		}

		// Case 1: valid (or log_only, which you treat as valid after logging)
		if status.Valid {
			if status.Action == VALogOnly {
				cmn.DebugMsg(cmn.DbgLvlWarn, "[DEBUG-Worker] %s: load_validation -> log_only for URL %s", id, url)
			}
			documentAccepted = true
		} else {
			switch status.Action {
			case VARetry:
				used := validationRetryBudget[status.RetryKey]
				if used < status.MaxRetries {
					validationRetryBudget[status.RetryKey] = used + 1
					// Guard general retry exhaustion
					if !(maxRetries > 0 && retries >= maxRetries) {
						continue // outer loop will reload
					}
					cause := fmt.Errorf("%w: load validation retry budget exhausted for %s", ErrValidationNotSatisfied, status.RetryKey)
					return nil, "", ctx.pageFailure(FailureValidationRetryExhausted, "load_validation", url, currentURL, retries, status.RetryKey, cause)
				}
				// Rule retry budget exhausted → fall back to general retry
				if !(maxRetries > 0 && retries >= maxRetries) {
					continue
				}
				cause := fmt.Errorf("%w: load validation retry budget exhausted for %s", ErrValidationNotSatisfied, status.RetryKey)
				return nil, "", ctx.pageFailure(FailureValidationRetryExhausted, "load_validation", url, currentURL, retries, status.RetryKey, cause)

			case VANone:
				// No explicit action; rely on general retry policy
				if !(maxRetries > 0 && retries >= maxRetries) {
					continue
				}
				cause := fmt.Errorf("%w: load validation did not satisfy configured checks", ErrValidationNotSatisfied)
				return nil, "", ctx.pageFailure(FailureValidationRetryExhausted, "load_validation", url, currentURL, retries, status.RetryKey, cause)

			case VASkip:
				return wd, "", ctx.pageFailure(FailureValidationSkip, "load_validation", url, currentURL, retries, status.RetryKey, fmt.Errorf("%w: page skipped by validation", ErrValidationSkip))

			case VAFail:
				return nil, "", ctx.pageFailure(FailureValidationFail, "load_validation", url, currentURL, retries, status.RetryKey, fmt.Errorf("%w: page validation failed", ErrValidationFail))
			}
		}
		// Page validation returned Ok
		if documentAccepted {
			break
		}

		if retries == maxRetries && maxRetries > 0 {
			cause := fmt.Errorf("%w: load validation retry attempts exhausted", ErrValidationNotSatisfied)
			return nil, "", ctx.pageFailure(FailureValidationRetryExhausted, "load_validation", url, currentURL, retries, "", cause)
		}
		cmn.DebugMsg(cmn.DbgLvlDebug3, "[DEBUG-Worker] %s: Retrying navigation to %s (%d/%d)", id, url, retries+1, maxRetries)
	}
	if !documentAccepted {
		return nil, "", ctx.pageFailure(FailureValidationFail, "load_validation", url, "", maxRetries, "", fmt.Errorf("%w: navigation ended without an accepted document", ErrValidationNotSatisfied))
	}

	// Action Rules may have changed the effective document. The outcome is
	// refreshed again after Action Rules below; validation state is carried
	// only while the document identity is unchanged.

	// Get Session Cookies
	err = getCookies(ctx, &wd)
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "[DEBUG-Worker] %s: failed to get cookies: %v", id, err)
	}

	// Get the Mime Type of the page
	docType := inferDocumentType(url, &wd)
	cmn.DebugMsg(cmn.DbgLvlDebug3, "[DEBUG-Worker] %s: Document Type: %s", id, docType)

	if docTypeIsHTML(docType) || (strings.TrimSpace(docType) == "") {
		// WaitForDomComplete
		startTime := time.Now()
		err = waitForDomComplete(wd, 5*time.Second)
		if err != nil {
			cmn.DebugMsg(cmn.DbgLvlError, "[DEBUG-Worker] %s: waitForDomComplete error: %v", id, err)
		}
		elapsed := time.Since(startTime)
		// Sum elapsed to last wait time
		ctx.Status.AddLastWait(elapsed.Seconds())

		// Check current URL
		_, err := wd.CurrentURL()
		if err != nil {
			return wd, docType, fmt.Errorf("failed to get current URL after navigation: %v", err)
		}

		// Run Action Rules if any
		processActionRules(&wd, ctx, url)

		// Action Rules can navigate (including browser-executed plugins).
		// Revalidate the effective document before it is reported as the
		// loaded page: a browser error document or confirmed transport
		// failure must never reach collection or indexing.
		finalURL, finalErr := wd.CurrentURL()
		if finalErr != nil {
			return wd, docType, fmt.Errorf("failed to get current URL after action rules: %v", finalErr)
		}
		if navErr := ctx.revalidateDocumentAfterActions(url, finalURL, maxRetries); navErr != nil {
			return wd, docType, navErr
		}
		if ctx.robotsCheckingEnabled() {
			if allowed, reason := ctx.robotsDecision(finalURL); !allowed {
				cmn.DebugMsg(cmn.DbgLvlWarn,
					"[DEBUG-Worker] %s: refusing document %s after action rules: %s", id, finalURL, reason)
				return wd, docType, fmt.Errorf("%w: final document %s after actions (%s)", errRobotsDisallowed, finalURL, reason)
			}
		}
		if purpose == urlPurposePage && ctx.finalURLScopeEnforced() {
			if !ctx.finalURLAllowed(url, finalURL) {
				cmn.DebugMsg(cmn.DbgLvlWarn,
					"[DEBUG-Worker] %s: refusing document %s after action rules: outside source scope", id, finalURL)
				return wd, docType, ctx.pageFailure(FailureFinalURLScope, "final_url_scope_after_actions", url, finalURL, maxRetries, "", finalURLScopeError(url, finalURL))
			}
		}
	}

	// Get Post-Actions Cookies (if any)
	err = getCookies(ctx, &wd)
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "[DEBUG-Worker] %s: failed to get post-actions cookies: %v", id, err)
	}

	/*
		if ctx.config.Crawler.CollectXHR {
			// Stop listening for CDP events
			cancel()
			// Log all requests for debugging
			cmn.DebugMsg(cmn.DbgLvlDebug5, "Collected Events: %v", *collectedRequests)
		}
	*/

	if ctx.RefreshCrawlingTimer != nil {
		ctx.RefreshCrawlingTimer()
	}
	return wd, docType, nil
}

// rightClick simulates right-clicking on a link and opening it in the current tab using custom JavaScript
func rightClick(processCtx *ProcessContext, id string, url LinkItem) (retErr error) {
	// Lock the mutex to ensure only one goroutine accesses the vdi.WebDriver at a time
	processCtx.getURLMutex.Lock()
	defer processCtx.getURLMutex.Unlock()

	if err := processCtx.checkCrawlFence(); err != nil {
		return err
	}
	if err := processCtx.requireSessionCommand(); err != nil {
		return err
	}
	if processCtx.wd == nil || processCtx.VDIReturned {
		// If the VDI has returned, no new page document can be collected.
		return errNoPageCollected
	}

	var err error

	// Check if we are on the right page that should contain url.Link.
	pageURL, err := processCtx.wd.CurrentURL()
	if err != nil {
		processCtx.quarantineSession("right-click session unavailable")
		return fmt.Errorf("%s WebDriver session unavailable: %w", errCriticalError, err)
	}

	parentURL := resolveLinkURL(processCtx.source.URL, url.PageURL)
	if strings.TrimSpace(parentURL) == "" {
		parentURL = pageURL
	}
	// Navigate to the parent only when the browser is demonstrably elsewhere.
	// sameNavigationResource handles scheme/host/port/path equivalence without
	// the historical raw-string + "/" comparison.
	if !sameNavigationResource(pageURL, parentURL) && pageURL != parentURL {
		_, _, err := getURLContent(parentURL, processCtx.wd, 0, processCtx, id, urlPurposePage)
		if err != nil {
			return err
		}
		pageURL, err = processCtx.wd.CurrentURL()
		if err != nil {
			processCtx.quarantineSession("right-click parent session unavailable")
			return fmt.Errorf("%s WebDriver session unavailable: %w", errCriticalError, err)
		}
	}
	if err := processCtx.requireSessionCommand(); err != nil {
		return err
	}

	destination := strings.TrimSpace(url.ResolvedLink)
	if destination == "" {
		destination = resolveLinkURL(pageURL, url.Link)
	}
	if processCtx.robotsCheckingEnabled() {
		resolved, resolveErr := resolveRightClickDestination(processCtx.wd, url.Link)
		if resolveErr != nil {
			return fmt.Errorf("%w: %v", errRobotsDestinationUnresolved, resolveErr)
		}
		destination = resolved
		if guardErr := processCtx.guardRobotsDestination(destination); guardErr != nil {
			cmn.DebugMsg(cmn.DbgLvlWarn,
				"[DEBUG-Worker] %s: refusing right-click destination %s: %v", id, destination, guardErr)
			return guardErr
		}
	}
	if strings.TrimSpace(destination) == "" {
		return fmt.Errorf("%w: right-click destination is empty", errRobotsDestinationUnresolved)
	}

	// JavaScript to simulate right-click and open the link in the same tab.
	// The href is passed to a safely escaped CSS selector as an argument; it is
	// never interpolated into executable source.
	jsScript := `
		(function(selector) {
			var link = document.querySelector(selector);
			if (link) {
				var rightClickEvent = new MouseEvent('contextmenu', {
					bubbles: true,
					cancelable: true,
					view: window,
					button: 2
				});
				link.dispatchEvent(rightClickEvent);
				window.location.href = link.href;
				return { success: "Opened link in the same tab: " + link.href };
			} else {
				return { error: "Right-click link was not found" };
			}
		})(arguments[0]);
	`

	if err := processCtx.checkCrawlFence(); err != nil {
		return err
	}
	if err := processCtx.requireSessionCommand(); err != nil {
		return err
	}
	windowBefore := safeWindowHandle(processCtx.wd)
	handlesBefore := safeWindowHandles(processCtx.wd)
	processCtx.beginPageNavigationEvidence()
	result, err := processCtx.wd.ExecuteScript(jsScript, []interface{}{linkHrefCSSSelector(url.Link)})
	if err != nil {
		return processCtx.classifyClickOperationError("right-click", err)
	}
	if resultMap, ok := result.(map[string]interface{}); ok {
		if _, lookupFailed := resultMap["error"]; lookupFailed {
			return errors.New("right-click link lookup failed")
		}
	}
	if processCtx.config.Crawler.CollectXHR {
		if hookErr := addXHRHook(&processCtx.wd); hookErr != nil {
			cmn.DebugMsg(cmn.DbgLvlError, "[DEBUG-Worker] %s: Failed to add XHR hook: %v", id, hookErr)
		}
	}

	// Wait for the page to load (adjustable delay based on configuration)
	delay := exi.GetFloat(processCtx.config.Crawler.Interval)
	_, _ = vdiSleep(processCtx, delay)

	if err := processCtx.checkCrawlFence(); err != nil {
		return err
	}
	if err := processCtx.requireSessionCommand(); err != nil {
		return err
	}

	// Check the actual landed URL before Action Rules run. A browser-managed
	// redirect can already have requested a denied document; the acceptance
	// check prevents its content from being processed by rules or collection.
	currentURL, currentErr := processCtx.wd.CurrentURL()
	if currentErr != nil {
		processCtx.quarantineSession("right-click landing session unavailable")
		return fmt.Errorf("%s WebDriver session unavailable: %w", errCriticalError, currentErr)
	}
	windowAfter := safeWindowHandle(processCtx.wd)
	if extras := newWindowHandles(processCtx.wd, handlesBefore); len(extras) > 0 {
		closeWindowHandles(processCtx, processCtx.wd, extras, windowBefore)
		return errClickNewWindow
	}
	if windowBefore != "" && windowAfter != "" && windowBefore != windowAfter {
		restoreWindowHandle(processCtx.wd, windowBefore)
		return errClickNewWindow
	}
	if processCtx.finalURLScopeEnforced() {
		if !processCtx.finalURLAllowed(destination, currentURL) {
			cmn.DebugMsg(cmn.DbgLvlWarn,
				"[DEBUG-Worker] %s: rejecting right-click document after navigation %s: outside source scope", id, currentURL)
			return finalURLScopeError(destination, currentURL)
		}
	}
	if processCtx.robotsCheckingEnabled() {
		if allowed, reason := processCtx.robotsDecision(currentURL); !allowed {
			cmn.DebugMsg(cmn.DbgLvlWarn,
				"[DEBUG-Worker] %s: rejecting right-click document after navigation %s: %s", id, currentURL, reason)
			return fmt.Errorf("%w: final document %s after navigation (%s)", errRobotsDisallowed, currentURL, reason)
		}
	}
	if redirectNotPermitted(destination, currentURL, processCtx.redirectsFollowingPermitted()) {
		return fmt.Errorf("redirect not permitted: right-click landed on %s", currentURL)
	}
	if domErr := waitForDomComplete(processCtx.wd, 5*time.Second); domErr != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "[DEBUG-Worker] %s: waitForDomComplete error: %v", id, domErr)
	}
	currentURL, currentErr = processCtx.wd.CurrentURL()
	if currentErr != nil {
		return fmt.Errorf("failed to get right-click landing URL after document readiness: %v", currentErr)
	}
	if navErr := processCtx.validateNavigatedDocument(destination, currentURL, urlPurposePage, 0); navErr != nil {
		return navErr
	}
	if err := processCtx.validateClickedDocument(); err != nil {
		return err
	}

	cmn.DebugMsg(cmn.DbgLvlDebug5, "Worker %s: Had to open '%s' link in the same tab were we had: %s\n", id, url.Link, currentURL)

	// Execute any action rules after the link is opened.
	if err := processCtx.checkCrawlFence(); err != nil {
		return err
	}
	if err := processCtx.requireSessionCommand(); err != nil {
		return err
	}
	processActionRules(&processCtx.wd, processCtx, currentURL)
	if processCtx.RefreshCrawlingTimer != nil {
		processCtx.RefreshCrawlingTimer()
	}

	// Re-Check current URL (because some Action Rules may change the URL)
	currentURL, postErr := processCtx.wd.CurrentURL()
	if postErr != nil {
		return processCtx.classifyClickOperationError("right-click post-action URL", postErr)
	}

	if processCtx.finalURLScopeEnforced() {
		if !processCtx.finalURLAllowed(destination, currentURL) {
			cmn.DebugMsg(cmn.DbgLvlWarn,
				"[DEBUG-Worker] %s: refusing right-click document %s after actions: outside source scope", id, currentURL)
			return finalURLScopeError(destination, currentURL)
		}
	}

	// Reject a final document that the acquired policy denies before any
	// detection, extraction or indexing happens.
	if processCtx.robotsCheckingEnabled() {
		if allowed, reason := processCtx.robotsDecision(currentURL); !allowed {
			cmn.DebugMsg(cmn.DbgLvlWarn,
				"[DEBUG-Worker] %s: refusing right-click document %s after actions: %s", id, currentURL, reason)
			return fmt.Errorf("%w: final document %s after actions (%s)", errRobotsDisallowed, currentURL, reason)
		}
	}
	if err := processCtx.checkCrawlFence(); err != nil {
		return err
	}
	if err := processCtx.requireSessionCommand(); err != nil {
		return err
	}
	if navErr := processCtx.revalidateDocumentAfterActions(destination, currentURL, 0); navErr != nil {
		return navErr
	}
	windowAfter = safeWindowHandle(processCtx.wd)
	if extras := newWindowHandles(processCtx.wd, handlesBefore); len(extras) > 0 {
		closeWindowHandles(processCtx, processCtx.wd, extras, windowBefore)
		return errClickNewWindow
	}
	if landingErr := classifyClickLanding(pageURL, currentURL, windowBefore, windowAfter); landingErr != nil {
		if landingErr == errClickNewWindow {
			restoreWindowHandle(processCtx.wd, windowBefore)
		}
		return landingErr
	}

	// Allocate pageCache object
	pageCache := PageInfo{}
	pageCache.DocumentOutcome = processCtx.currentDocumentOutcomeSnapshot()

	// Collect Detected Technologies
	detectCtx := detect.DContext{
		CtxID:        processCtx.GetContextID(),
		RuntimeScope: runtimeScope(processCtx),
		TargetURL:    currentURL,
		ResponseBody: nil,
		Header:       nil,
		HSSLInfo:     nil,
		WD:           &processCtx.wd,
		RE:           processCtx.re,
		Config:       &processCtx.config,
	}
	detectedTech := detect.DetectTechnologies(&detectCtx)
	if detectedTech != nil {
		pageCache.DetectedTech = *detectedTech
		addDetectionProducedByRules(currentCrowlerMeta(processCtx), processCtx.re, processCtx.GetContextID(), runtimeScope(processCtx), *detectedTech)
		publishDetectionResults(processCtx, currentURL, detectedTech)
	}
	if processCtx.RefreshCrawlingTimer != nil {
		processCtx.RefreshCrawlingTimer()
	}

	// Stop pending page fetches before extraction, matching the recursive path.
	_ = StopJavaScriptFetches(&processCtx.wd)

	// Extract page information and cache it for indexing
	docType := inferDocumentType(currentURL, &processCtx.wd)
	err = extractPageInfo(&processCtx.wd, processCtx, docType, &pageCache)
	if err != nil {
		var pageErr *PageFailureError
		if strings.Contains(err.Error(), errCriticalError) || errors.As(err, &pageErr) {
			return err
		}
		cmn.DebugMsg(cmn.DbgLvlError, errWExtractingPageInfo, id, err)
	}
	pageCache.sourceID = processCtx.source.ID
	pageCache.Keywords = extractKeywords(pageCache)
	pageCache.Links = append(pageCache.Links, extractLinks(processCtx, pageCache.HTML, currentURL)...)

	// Cookies are collected after navigation and after Action Rules, matching
	// the recursive path. Cookie policy/reset semantics remain unchanged.
	if cookieErr := getCookies(processCtx, &processCtx.wd); cookieErr != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "[DEBUG-Worker] %s: failed to get cookies: %v", id, cookieErr)
	}

	// Optional performance metrics and page events are governed by the same
	// flags as the recursive path. Missing telemetry is never an indexing error.
	if processCtx.config.Crawler.CollectPerfMetrics {
		collectNavigationMetrics(&processCtx.wd, &pageCache)
	}
	collectPageLogsIfEnabled(processCtx, &pageCache)

	// Collect XHR
	if processCtx.config.Crawler.CollectXHR {
		collectXHR(processCtx, &pageCache)
	}

	// Clear HTML and content if not required
	if !processCtx.config.Crawler.CollectHTML {
		pageCache.HTML = ""
	}
	if !processCtx.config.Crawler.CollectContent {
		pageCache.BodyText = ""
	}

	// Index the effective absolute document.
	if processCtx.VDIReturned {
		return errNoPageCollected
	}
	pageCache.Config = &processCtx.config
	_, indexErr := indexPage(processCtx, currentURL, &pageCache)
	if indexErr != nil {
		cmn.DebugMsg(cmn.DbgLvlError, errWorkerLog, id, currentURL, indexErr)
		retErr = indexErr
	}

	// Mark the link as visited and add new links to the process context.
	processCtx.markVisitedLinks(destination, currentURL)

	if len(pageCache.Links) > 0 {
		func() {
			processCtx.linksMutex.Lock()
			defer processCtx.linksMutex.Unlock()
			processCtx.newLinks = append(processCtx.newLinks, pageCache.Links...)
		}()
	}

	// Return to the parent only when the click actually changed the document.
	// A no-op click, download or new-tab action must not move the browser to an
	// unrelated history entry. A restoration failure is returned only when no
	// earlier collection/indexing error already explains the failed page.
	if !sameNavigationResource(pageURL, currentURL) && pageURL != currentURL {
		if backErr := goBackTo(processCtx, pageURL); backErr != nil {
			cmn.DebugMsg(cmn.DbgLvlError, "Worker %s: Error navigating back: %v\n", id, backErr)
			if retErr == nil {
				// The clicked/right-clicked page document was already indexed.
				// Preserve that successful page collection and report the
				// restoration failure as a post-collection error.
				retErr = markPostCollectionError(backErr)
			}
		}
	}

	return retErr
}

// goBackTo returns to the expected parent document and verifies the browser
// actually reached it. A no-op or unrelated history entry is a restoration
// failure, not silent success.
// historyRestoreTimeout bounds the history-only restoration wait. It is a
// variable so deterministic tests can shorten it; production keeps the
// established five-second budget.
var historyRestoreTimeout = 5 * time.Second

func goBackTo(processCtx *ProcessContext, expectedURL string) error {
	if processCtx == nil || processCtx.wd == nil {
		return errors.New("WebDriver is nil")
	}
	if err := processCtx.checkCrawlFence(); err != nil {
		return err
	}
	if err := processCtx.requireSessionCommand(); err != nil {
		return err
	}
	if _, err := processCtx.wd.ExecuteScript("window.history.back();", nil); err != nil {
		return fmt.Errorf("Failed to navigate back: %v", err)
	}
	deadline := time.Now().Add(historyRestoreTimeout)
	for {
		if err := processCtx.checkCrawlFence(); err != nil {
			return err
		}
		currentURL, err := processCtx.wd.CurrentURL()
		if err != nil {
			return fmt.Errorf("failed to verify history restoration: %w", err)
		}
		if strings.TrimSpace(expectedURL) == "" || sameNavigationResource(expectedURL, currentURL) || expectedURL == currentURL {
			if domErr := waitForDomComplete(processCtx.wd, 5*time.Second); domErr != nil {
				return fmt.Errorf("history restoration reached %s but document was not ready: %w", currentURL, domErr)
			}
			if processCtx.RefreshCrawlingTimer != nil {
				processCtx.RefreshCrawlingTimer()
			}
			return nil
		}
		if time.Now().After(deadline) {
			// Action Rules and alternative links can add history entries, so
			// one history back may not reach the page that contained the
			// clicked link. Restore the known parent deterministically instead
			// of leaving the browser on an unrelated document.
			return restoreParentDirectly(processCtx, expectedURL, currentURL)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// restoreParentDirectly re-navigates to the known parent after history
// restoration failed. It is a bounded, explicit navigation, not a second click:
// no Action Rules, extraction or indexing run for it.
func restoreParentDirectly(processCtx *ProcessContext, expectedURL, currentURL string) error {
	if err := processCtx.checkCrawlFence(); err != nil {
		return err
	}
	if err := processCtx.requireSessionCommand(); err != nil {
		return err
	}
	if strings.TrimSpace(expectedURL) == "" {
		return nil
	}
	if err := getWithTimeout(processCtx.crawlContext(), &processCtx.wd, expectedURL, 30*time.Second); err != nil {
		if errors.Is(err, browser.ErrNavigationUncertain) {
			processCtx.quarantineUncertainNavigation("history restoration outcome uncertain", err)
		}
		return fmt.Errorf("history restoration did not reach %s (current %s) and direct restoration failed: %w", expectedURL, currentURL, err)
	}
	if domErr := waitForDomComplete(processCtx.wd, 5*time.Second); domErr != nil {
		return fmt.Errorf("direct parent restoration reached %s but document was not ready: %w", expectedURL, domErr)
	}
	restored, err := processCtx.wd.CurrentURL()
	if err != nil {
		return fmt.Errorf("failed to verify direct parent restoration: %w", err)
	}
	if !sameNavigationResource(expectedURL, restored) && expectedURL != restored {
		return fmt.Errorf("direct parent restoration did not reach expected document %s (current %s)", expectedURL, restored)
	}
	if processCtx.RefreshCrawlingTimer != nil {
		processCtx.RefreshCrawlingTimer()
	}
	return nil
}

// resolveLinkURL resolves an extracted href against the page that contains
// it. It preserves the href unchanged when either side is not a usable URL;
// callers still apply their normal validation and policy checks.
func resolveLinkURL(baseURL, href string) string {
	href = strings.TrimSpace(href)
	if href == "" {
		return ""
	}
	reference, err := url.Parse(href)
	if err != nil {
		return href
	}
	if reference.IsAbs() {
		return reference.String()
	}
	base, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || base.Scheme == "" || base.Host == "" {
		return href
	}
	return base.ResolveReference(reference).String()
}

// linkHrefCSSSelector builds an exact href attribute selector for a human
// click. Attribute values are escaped rather than interpolated into executable
// JavaScript.
func linkHrefCSSSelector(href string) string {
	var selector strings.Builder
	selector.WriteString(`a[href="`)
	for _, char := range href {
		switch char {
		case '\\', '"':
			selector.WriteByte('\\')
			selector.WriteRune(char)
		case '\n', '\r', '\f':
			fmt.Fprintf(&selector, `\%x `, char)
		default:
			if char < 0x20 {
				fmt.Fprintf(&selector, `\%x `, char)
				continue
			}
			selector.WriteRune(char)
		}
	}
	selector.WriteString(`"]`)
	return selector.String()
}

// findLinkElement locates the anchor by its extracted href. The link-text
// fallback keeps compatibility with legacy pages whose visible text happens to
// equal the URL, but exact href matching is the primary human path.
func findLinkElement(wd vdi.WebDriver, href string) (vdi.WebElement, error) {
	href = strings.TrimSpace(href)
	if href == "" {
		return nil, errors.New("link href is empty")
	}
	element, err := wd.FindElement(vdi.ByCSSSelector, linkHrefCSSSelector(href))
	if err == nil && element != nil {
		return element, nil
	}
	return wd.FindElement(vdi.ByLinkText, href)
}

// classifyClickOperationError converts an unavailable WebDriver session into
// a terminal crawl error. A click is potentially non-idempotent, so the helper
// never reconnects or replays it; the session is quarantined and the worker
// terminates the affected crawl.
func (ctx *ProcessContext) classifyClickOperationError(operation string, err error) error {
	if err == nil {
		return nil
	}
	if ctx != nil && isWebDriverSessionUnavailable(err) {
		ctx.quarantineSession("click session unavailable")
		return fmt.Errorf("%s %s failed: WebDriver session unavailable: %w", errCriticalError, operation, err)
	}
	return err
}

func safeWindowHandle(wd vdi.WebDriver) (handle string) {
	if wd == nil {
		return ""
	}
	defer func() {
		if recover() != nil {
			handle = ""
		}
	}()
	handle, _ = wd.CurrentWindowHandle()
	return strings.TrimSpace(handle)
}

// safeWindowHandles returns the current browsing-context handles. A driver that
// cannot answer the command returns nil, so callers fall back to the single
// current-handle comparison instead of treating "unknown" as "no new window".
func safeWindowHandles(wd vdi.WebDriver) (handles []string) {
	if wd == nil {
		return nil
	}
	defer func() {
		if recover() != nil {
			handles = nil
		}
	}()
	raw, err := wd.WindowHandles()
	if err != nil {
		return nil
	}
	for _, handle := range raw {
		if handle = strings.TrimSpace(handle); handle != "" {
			handles = append(handles, handle)
		}
	}
	return handles
}

// newWindowHandles returns handles that did not exist before the operation.
func newWindowHandles(wd vdi.WebDriver, before []string) []string {
	if len(before) == 0 {
		return nil
	}
	known := make(map[string]struct{}, len(before))
	for _, handle := range before {
		known[handle] = struct{}{}
	}
	var added []string
	for _, handle := range safeWindowHandles(wd) {
		if _, exists := known[handle]; !exists {
			added = append(added, handle)
		}
	}
	return added
}

// closeWindowHandles closes auxiliary browsing contexts opened by a click and
// restores the original window. Closing a tab is a remote command: if it
// cannot be completed, the session is quarantined instead of being reused with
// an unknown window set.
func closeWindowHandles(ctx *ProcessContext, wd vdi.WebDriver, handles []string, restore string) bool {
	if wd == nil || len(handles) == 0 {
		return true
	}
	ok := true
	func() {
		defer func() {
			if recover() != nil {
				ok = false
			}
		}()
		for _, handle := range handles {
			if err := wd.SwitchWindow(handle); err != nil {
				ok = false
				continue
			}
			if err := wd.Close(); err != nil {
				ok = false
			}
		}
	}()
	restoreWindowHandle(wd, restore)
	if !ok && ctx != nil {
		ctx.quarantineUnsettledSession("auxiliary browser window cleanup failed")
	}
	return ok
}

func restoreWindowHandle(wd vdi.WebDriver, handle string) {
	if wd == nil || strings.TrimSpace(handle) == "" {
		return
	}
	defer func() { _ = recover() }()
	_ = wd.SwitchWindow(handle)
}

func classifyClickLanding(pageURL, currentURL string, windowBefore, windowAfter string) error {
	if strings.TrimSpace(windowBefore) != "" && strings.TrimSpace(windowAfter) != "" && windowBefore != windowAfter {
		return errClickNewWindow
	}
	if currentURL == pageURL {
		return errClickNoNavigation
	}
	if isBrowserNavigationErrorDocumentURL(currentURL) {
		return fmt.Errorf("click navigation reached a browser error page: %s", boundedOutcomeURL(currentURL))
	}
	if _, err := parseNavigationResource(currentURL); err != nil {
		// A download viewer or a browser-internal page is not a new HTTP(S)
		// document that the crawler can collect.
		return errClickNoNavigation
	}
	if sameNavigationResource(pageURL, currentURL) {
		return errClickSameDocument
	}
	return nil
}

func clickLink(processCtx *ProcessContext, id string, url LinkItem) (retErr error) {
	// Set getURLMutex to ensure only one goroutine is accessing the vdi.WebDriver at a time
	processCtx.getURLMutex.Lock()
	defer processCtx.getURLMutex.Unlock()

	if err := processCtx.checkCrawlFence(); err != nil {
		return err
	}
	if err := processCtx.requireSessionCommand(); err != nil {
		return err
	}
	if processCtx.wd == nil || processCtx.VDIReturned {
		// If the VDI has returned, no new page document can be collected.
		return errNoPageCollected
	}

	// Check if we are on the parent page that should contain url.Link. The
	// queued page URL can be relative, while CurrentURL is always absolute.
	pageURL, err := processCtx.wd.CurrentURL()
	if err != nil {
		processCtx.quarantineSession("human click session unavailable")
		return fmt.Errorf("%s WebDriver session unavailable: %w", errCriticalError, err)
	}
	parentURL := resolveLinkURL(processCtx.source.URL, url.PageURL)
	if strings.TrimSpace(parentURL) == "" {
		parentURL = pageURL
	}
	if !sameNavigationResource(pageURL, parentURL) && pageURL != parentURL {
		// Navigate to the parent page if not already there.
		_, _, err := getURLContent(parentURL, processCtx.wd, 0, processCtx, id, urlPurposePage)
		if err != nil {
			return err
		}
		pageURL, err = processCtx.wd.CurrentURL()
		if err != nil {
			processCtx.quarantineSession("human click parent session unavailable")
			return fmt.Errorf("%s WebDriver session unavailable: %w", errCriticalError, err)
		}
	}
	if err := processCtx.requireSessionCommand(); err != nil {
		return err
	}

	// Locate the anchor by the extracted href. ByLinkText expects visible link
	// text, which is not normally the URL, so it cannot implement human link
	// discovery reliably.
	element, err := findLinkElement(processCtx.wd, url.Link)
	if err != nil {
		return processCtx.classifyClickOperationError("human link lookup", err)
	}
	if err := processCtx.checkCrawlFence(); err != nil {
		return err
	}
	if err := processCtx.requireSessionCommand(); err != nil {
		return err
	}

	// The queued href can be relative. Resolve it against the parent document
	// so post-navigation comparisons use the same absolute representation as
	// CurrentURL. The browser-resolved element href remains authoritative when
	// robots checking needs a click-destination decision.
	destination := strings.TrimSpace(url.ResolvedLink)
	if destination == "" {
		destination = resolveLinkURL(pageURL, url.Link)
	}
	if processCtx.robotsCheckingEnabled() {
		resolved, resolveErr := resolveLinkElementDestination(element, pageURL)
		if resolveErr != nil {
			return fmt.Errorf("%w: %v", errRobotsDestinationUnresolved, resolveErr)
		}
		destination = resolved
		if guardErr := processCtx.guardRobotsDestination(destination); guardErr != nil {
			cmn.DebugMsg(cmn.DbgLvlWarn,
				"[DEBUG-Worker] %s: refusing click destination %s: %v", id, destination, guardErr)
			return guardErr
		}
	}
	if strings.TrimSpace(destination) == "" {
		return fmt.Errorf("%w: click destination is empty", errRobotsDestinationUnresolved)
	}

	if err := processCtx.checkCrawlFence(); err != nil {
		return err
	}
	if err := processCtx.requireSessionCommand(); err != nil {
		return err
	}
	windowBefore := safeWindowHandle(processCtx.wd)
	handlesBefore := safeWindowHandles(processCtx.wd)
	processCtx.beginPageNavigationEvidence()
	// Click the element
	err = element.Click()
	if err != nil {
		return processCtx.classifyClickOperationError("human click", err)
	}
	if processCtx.config.Crawler.CollectXHR {
		if hookErr := addXHRHook(&processCtx.wd); hookErr != nil {
			cmn.DebugMsg(cmn.DbgLvlError, "[DEBUG-Worker] %s: Failed to add XHR hook: %v", id, hookErr)
		}
	}

	// Wait for Page to Load
	delay := exi.GetFloat(processCtx.config.Crawler.Interval)
	_, _ = vdiSleep(processCtx, delay) // Pause to let page load

	if err := processCtx.checkCrawlFence(); err != nil {
		return err
	}
	if err := processCtx.requireSessionCommand(); err != nil {
		return err
	}

	// Check current URL
	currentURL, currentErr := processCtx.wd.CurrentURL()
	if currentErr != nil {
		processCtx.quarantineSession("human click landing session unavailable")
		return fmt.Errorf("%s WebDriver session unavailable: %w", errCriticalError, currentErr)
	}
	windowAfter := safeWindowHandle(processCtx.wd)
	if extras := newWindowHandles(processCtx.wd, handlesBefore); len(extras) > 0 {
		closeWindowHandles(processCtx, processCtx.wd, extras, windowBefore)
		return errClickNewWindow
	}
	if windowBefore != "" && windowAfter != "" && windowBefore != windowAfter {
		restoreWindowHandle(processCtx.wd, windowBefore)
		return errClickNewWindow
	}
	if processCtx.finalURLScopeEnforced() {
		if !processCtx.finalURLAllowed(destination, currentURL) {
			cmn.DebugMsg(cmn.DbgLvlWarn,
				"[DEBUG-Worker] %s: rejecting clicked document after navigation %s: outside source scope", id, currentURL)
			return finalURLScopeError(destination, currentURL)
		}
	}
	if processCtx.robotsCheckingEnabled() {
		if allowed, reason := processCtx.robotsDecision(currentURL); !allowed {
			cmn.DebugMsg(cmn.DbgLvlWarn,
				"[DEBUG-Worker] %s: rejecting clicked document after navigation %s: %s", id, currentURL, reason)
			return fmt.Errorf("%w: final document %s after navigation (%s)", errRobotsDisallowed, currentURL, reason)
		}
	}
	if redirectNotPermitted(destination, currentURL, processCtx.redirectsFollowingPermitted()) {
		return fmt.Errorf("redirect not permitted: click landed on %s", currentURL)
	}
	if domErr := waitForDomComplete(processCtx.wd, 5*time.Second); domErr != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "[DEBUG-Worker] %s: waitForDomComplete error: %v", id, domErr)
	}
	currentURL, currentErr = processCtx.wd.CurrentURL()
	if currentErr != nil {
		return fmt.Errorf("failed to get clicked URL after document readiness: %v", currentErr)
	}
	if navErr := processCtx.validateNavigatedDocument(destination, currentURL, urlPurposePage, 0); navErr != nil {
		return navErr
	}
	if err := processCtx.validateClickedDocument(); err != nil {
		return err
	}

	// Execute Action Rules against the effective clicked document.
	if err := processCtx.checkCrawlFence(); err != nil {
		return err
	}
	if err := processCtx.requireSessionCommand(); err != nil {
		return err
	}
	processActionRules(&processCtx.wd, processCtx, currentURL)

	// Re-Get current URL (because some Action Rules may change the URL)
	currentURL, postErr := processCtx.wd.CurrentURL()
	if postErr != nil {
		return processCtx.classifyClickOperationError("human post-action URL", postErr)
	}

	if processCtx.finalURLScopeEnforced() {
		if !processCtx.finalURLAllowed(destination, currentURL) {
			cmn.DebugMsg(cmn.DbgLvlWarn,
				"[DEBUG-Worker] %s: refusing clicked document %s after actions: outside source scope", id, currentURL)
			return finalURLScopeError(destination, currentURL)
		}
	}

	// Reject a final document that the acquired policy denies before any
	// detection, extraction or indexing happens.
	if processCtx.robotsCheckingEnabled() {
		if allowed, reason := processCtx.robotsDecision(currentURL); !allowed {
			cmn.DebugMsg(cmn.DbgLvlWarn,
				"[DEBUG-Worker] %s: refusing clicked document %s after actions: %s", id, currentURL, reason)
			return fmt.Errorf("%w: final document %s after actions (%s)", errRobotsDisallowed, currentURL, reason)
		}
	}
	if err := processCtx.checkCrawlFence(); err != nil {
		return err
	}
	if err := processCtx.requireSessionCommand(); err != nil {
		return err
	}
	if navErr := processCtx.revalidateDocumentAfterActions(destination, currentURL, 0); navErr != nil {
		return navErr
	}
	windowAfter = safeWindowHandle(processCtx.wd)
	if extras := newWindowHandles(processCtx.wd, handlesBefore); len(extras) > 0 {
		closeWindowHandles(processCtx, processCtx.wd, extras, windowBefore)
		return errClickNewWindow
	}
	if landingErr := classifyClickLanding(pageURL, currentURL, windowBefore, windowAfter); landingErr != nil {
		if landingErr == errClickNewWindow {
			restoreWindowHandle(processCtx.wd, windowBefore)
		}
		return landingErr
	}

	// Get docType (because some Action Rules may change the URL)
	docType := inferDocumentType(currentURL, &processCtx.wd)

	// Allocate pageCache object
	pageCache := PageInfo{}
	pageCache.DocumentOutcome = processCtx.currentDocumentOutcomeSnapshot()

	// Collect Detected Technologies
	detectCtx := detect.DContext{
		CtxID:        processCtx.GetContextID(),
		RuntimeScope: runtimeScope(processCtx),
		TargetURL:    currentURL,
		ResponseBody: nil,
		Header:       nil,
		HSSLInfo:     nil,
		WD:           &processCtx.wd,
		RE:           processCtx.re,
		Config:       &processCtx.config,
	}
	detectedTech := detect.DetectTechnologies(&detectCtx)
	if detectedTech != nil {
		pageCache.DetectedTech = *detectedTech
		addDetectionProducedByRules(currentCrowlerMeta(processCtx), processCtx.re, processCtx.GetContextID(), runtimeScope(processCtx), *detectedTech)
		publishDetectionResults(processCtx, currentURL, detectedTech)
	}

	// Stop pending page fetches before extraction, matching the recursive path.
	_ = StopJavaScriptFetches(&processCtx.wd)

	// Extract page information
	err = extractPageInfo(&processCtx.wd, processCtx, docType, &pageCache)
	if err != nil {
		var pageErr *PageFailureError
		if strings.Contains(err.Error(), errCriticalError) || errors.As(err, &pageErr) {
			return err
		}
		cmn.DebugMsg(cmn.DbgLvlError, errWExtractingPageInfo, id, err)
	}
	pageCache.sourceID = processCtx.source.ID
	pageCache.Keywords = extractKeywords(pageCache)
	pageCache.Links = append(pageCache.Links, extractLinks(processCtx, pageCache.HTML, currentURL)...)
	urlItem := LinkItem{
		PageURL:      currentURL,
		Link:         currentURL,
		ResolvedLink: currentURL,
		ElementID:    "",
	}
	pageCache.Links = append(pageCache.Links, urlItem)

	// Cookies are collected after navigation and after Action Rules, matching
	// the recursive path. Cookie policy/reset semantics remain unchanged.
	if cookieErr := getCookies(processCtx, &processCtx.wd); cookieErr != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "[DEBUG-Worker] %s: failed to get cookies: %v", id, cookieErr)
	}

	// Optional performance metrics and page events are governed by the same
	// flags as the recursive path. Missing telemetry is never an indexing error.
	if processCtx.config.Crawler.CollectPerfMetrics {
		collectNavigationMetrics(&processCtx.wd, &pageCache)
	}
	collectPageLogsIfEnabled(processCtx, &pageCache)

	// Collect XHR
	if processCtx.config.Crawler.CollectXHR {
		collectXHR(processCtx, &pageCache)
	}

	if !processCtx.config.Crawler.CollectHTML {
		// If we don't need to collect HTML content, clear it
		pageCache.HTML = ""
	}

	if !processCtx.config.Crawler.CollectContent {
		// If we don't need to collect content, clear it
		pageCache.BodyText = ""
	}

	// Index the effective clicked document. This keeps the authoritative page
	// URL absolute when the extracted href was relative.
	if processCtx.VDIReturned {
		return errNoPageCollected
	}
	pageCache.Config = &processCtx.config
	_, indexErr := indexPage(processCtx, currentURL, &pageCache)
	if indexErr != nil {
		cmn.DebugMsg(cmn.DbgLvlError, errWorkerLog, id, currentURL, indexErr)
		retErr = indexErr
	}
	processCtx.markVisitedLinks(destination, currentURL)

	// Add the new links to the process context
	if len(pageCache.Links) > 0 {
		processCtx.linksMutex.Lock()
		defer processCtx.linksMutex.Unlock()
		processCtx.newLinks = append(processCtx.newLinks, pageCache.Links...)
	}

	// Return to the parent only when the click actually changed the document.
	// A no-op click, download or new-tab action must not move the browser to an
	// unrelated history entry.
	if !sameNavigationResource(pageURL, currentURL) && pageURL != currentURL {
		if backErr := goBackTo(processCtx, pageURL); backErr != nil {
			cmn.DebugMsg(cmn.DbgLvlError, "Worker %s: Error navigating back: %v\n", id, backErr)
			if retErr == nil {
				// The clicked page document was already indexed. Preserve that
				// successful page collection across a later restoration error.
				retErr = markPostCollectionError(backErr)
			}
		}
	}

	return retErr
}

func processJobVDI(processCtx *ProcessContext, id string, url string, skippedURLs []LinkItem, processJobStartTime time.Time) (*PageInfo, string, error) {
	// Set getURLMutex to ensure only one goroutine is accessing the vdi.WebDriver at a time
	processCtx.getURLMutex.Lock()
	defer processCtx.getURLMutex.Unlock()
	cmn.DebugMsg(cmn.DbgLvlDebug, "[DEBUG-Worker] %s: Starting processJob with '%s'\n", id, url)
	if err := processCtx.checkCrawlFence(); err != nil {
		return nil, "", err
	}
	if err := processCtx.requireSessionCommand(); err != nil {
		return nil, "", err
	}

	if processCtx.VDIReturned {
		// If the VDI session has been returned no page document can be collected.
		return nil, "", errNoPageCollected
	}

	// Get the HTML content of the page
	cmn.DebugMsg(cmn.DbgLvlDebug3, "[DEBUG-Worker] %s: Getting HTML content for '%s'\n", id, url)
	startTime := time.Now()
	htmlContent, docType, err := getURLContent(url, processCtx.wd, 1, processCtx, id, urlPurposePage)
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "Worker %s: Error getting HTML content for '%s': %v. Moving to next Link if any.\n", id, url, err)
		return nil, "", err
	}
	if processCtx.VDIReturned {
		return nil, "", errNoPageCollected
	}
	elapsed := time.Since(startTime)
	cmn.DebugMsg(cmn.DbgLvlDebug3, "[DEBUG-Worker] %s: Successfully retrieved HTML content for '%s' in %v\n", id, url, elapsed)

	// Collect reusable browser-page data from the already-loaded page.
	cmn.DebugMsg(cmn.DbgLvlDebug3, "[DEBUG-Worker] %s: Collecting loaded page data for '%s'\n", id, url)
	startTime = time.Now()
	pageCache, currentURL, _, err := collectLoadedWebPage(processCtx, htmlContent, url, docType)
	if err != nil {
		return pageCache, currentURL, err
	}
	if processCtx.VDIReturned {
		return nil, "", errNoPageCollected
	}
	pageCache.Links = append(pageCache.Links, skippedURLs...)
	elapsed = time.Since(startTime)
	cmn.DebugMsg(cmn.DbgLvlDebug3, "[DEBUG-Worker] %s: Successfully collected loaded page data for '%s' in %v\n", id, currentURL, elapsed)

	// Delay before processing the next job (if total elapsed time is just few seconds)
	totalElapsedTime := time.Since(processJobStartTime)
	if totalElapsedTime < 30*time.Second {
		var totalDelay time.Duration
		if processCtx.config.Crawler.Delay != "0" {
			delay := exi.GetFloat(processCtx.config.Crawler.Delay)
			totalDelay, _ = vdiSleep(processCtx, delay)
		}
		processCtx.Status.SetLastDelay(totalDelay.Seconds())
	} else {
		processCtx.Status.SetLastDelay(totalElapsedTime.Seconds())
	}

	return pageCache, currentURL, nil
}

func moveMouseRandomly(wd vdi.WebDriver) {
	// Example: moving mouse via Rbee
	x := rand.IntN(1920) //nolint:gosec // We are using "math/rand/v2" here
	y := rand.IntN(1080) //nolint:gosec // We are using "math/rand/v2" here

	jsScript := fmt.Sprintf(`
		(function() {
			var xhr = new XMLHttpRequest();
			xhr.open("POST", "http://127.0.0.1:3000/v1/rb", true);
			xhr.setRequestHeader("Content-Type", "application/json;charset=UTF-8");
			var data = JSON.stringify({
				"Action": "moveMouse",
				"X": %d,
				"Y": %d
			});
			xhr.send(data);
		})();`, x, y)

	// Run the JavaScript in the browser
	_, err := wd.ExecuteScript(jsScript, nil)
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlDebug3, "[DEBUG-Mouse] failed to execute Rbee moveMouse: %v", err)
	}
}

func vdiSleep(ctx *ProcessContext, delay float64) (time.Duration, error) {
	if err := ctx.checkCrawlFence(); err != nil {
		return 0, err
	}
	if err := ctx.requireSessionCommand(); err != nil {
		return 0, err
	}
	driver := ctx.wd

	if driver == nil {
		return 0, errors.New("WebDriver is nil")
	}

	// Check if we have a SessionID
	sessionID := driver.SessionID()
	if strings.TrimSpace(sessionID) == "" {
		return 0, fmt.Errorf("invalid parameters: WebDriver SessionID is empty, unable to find session with id")
	}
	cmn.DebugMsg(cmn.DbgLvlDebug5, "[DEBUG-vdiSleep] Refreshing session with ID '%s'...", sessionID)

	sid := driver.SessionID()
	if strings.TrimSpace(sid) == "" {
		return 0, errors.New("WebDriver session ID is empty")
	}

	const minDelay = 3.0
	if delay < minDelay {
		delay = minDelay
	}

	// Divider formula for human-like polling rate
	divider := math.Log10(delay+1) * 10.0
	timeout := float64(ctx.config.Crawler.Timeout)

	if timeout > 0 && divider >= timeout {
		divider = timeout - 1.0
	}
	if divider <= 0 {
		divider = 1.0
	}

	waitDuration := time.Duration(delay * float64(time.Second))

	// Poll interval (keep-alive pings)
	pollSec := delay / divider
	if pollSec <= 0 {
		pollSec = 0.2 // sane fallback
	}
	pollInterval := time.Duration(pollSec * float64(time.Second))

	start := time.Now()
	cmn.DebugMsg(cmn.DbgLvlDebug3, "[DEBUG-Wait] Waiting for %.3f seconds...", delay)

	// Prevent the compiler from optimizing away keep-alive calls
	var seleniumKeepAliveSink any

	keepAliveWait := 0
	for {
		if err := ctx.checkCrawlFence(); err != nil {
			return 0, err
		}
		if err := ctx.requireSessionCommand(); err != nil {
			return 0, err
		}
		elapsed := time.Since(start)
		if elapsed >= waitDuration {
			break
		}

		// Keep-alive: must NOT be optimized out
		if keepAliveWait <= 0 {
			val, _ := driver.Title()
			seleniumKeepAliveSink = val
			if seleniumKeepAliveSink.(string) != "" {
				cmn.DebugMsg(cmn.DbgLvlDebug3, "[DEBUG-Wait] Sent keep-alive ping to VDI for page title: %s", seleniumKeepAliveSink)
			}
			keepAliveWait = 3 // every 3 iterations
		} else {
			keepAliveWait--
		}

		if ctx.RefreshCrawlingTimer != nil {
			ctx.RefreshCrawlingTimer()
		}

		remaining := waitDuration - time.Since(start)
		if remaining <= 0 {
			break
		}
		if pollInterval > remaining {
			time.Sleep(remaining)
		} else {
			time.Sleep(pollInterval)
		}
	}
	if seleniumKeepAliveSink == nil {
		cmn.DebugMsg(cmn.DbgLvlDebug5, "[DEBUG-Wait] keep-alive sink is nil (should not happen)")
	}

	if err := ctx.checkCrawlFence(); err != nil {
		return time.Since(start), err
	}
	if err := ctx.requireSessionCommand(); err != nil {
		return time.Since(start), err
	}
	// Simulated human mouse move
	moveMouseRandomly(driver)

	total := time.Since(start)
	cmn.DebugMsg(cmn.DbgLvlDebug3, "[DEBUG-Wait] Waited for %.3f seconds", total.Seconds())

	return total, nil
}

// Collects the performance metrics logs from the browser
func collectNavigationMetrics(wd *vdi.WebDriver, pageInfo *PageInfo) {
	// Retrieve Navigation Timing metrics
	const navigationTimingScript = `
		var timing = window.performance.timing;
		var metrics = {
			"dns_lookup": timing.domainLookupEnd - timing.domainLookupStart,
			"tcp_connection": timing.connectEnd - timing.connectStart,
			"time_to_first_byte": timing.responseStart - timing.requestStart,
			"content_load": timing.domContentLoadedEventEnd - timing.navigationStart,
			"page_load": timing.loadEventEnd - timing.navigationStart
		};
		return metrics;
	`

	// Execute JavaScript and retrieve metrics
	result, err := (*wd).ExecuteScript(navigationTimingScript, nil)
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "executing script: %v", err)
		return
	}

	// Convert the result to a map for easier processing
	metrics, ok := result.(map[string]interface{})
	if !ok {
		cmn.DebugMsg(cmn.DbgLvlError, "Failed to convert metrics to map[string]interface{}")
		return
	}

	// Process the metrics
	for key, value := range metrics {
		switch key {
		case optDNSLookup:
			pageInfo.PerfInfo.DNSLookup = value.(float64)
		case optTCPConn:
			pageInfo.PerfInfo.TCPConnection = value.(float64)
		case optTTFB:
			pageInfo.PerfInfo.TimeToFirstByte = value.(float64)
		case optContent:
			pageInfo.PerfInfo.ContentLoad = value.(float64)
		case optPageLoad:
			pageInfo.PerfInfo.PageLoad = value.(float64)
		}
	}
}

// CollectXHR collects the XHR requests from the browser
func collectXHR(ctx *ProcessContext, pageInfo *PageInfo) {
	if err := ctx.requireSessionCommand(); err != nil {
		cmn.DebugMsg(cmn.DbgLvlWarn, "skipping XHR collection after quarantine: %v", err)
		return
	}
	// Send a KeepSessionAlive to prevent session timeout
	err := KeepSessionAlive(ctx.wd)
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "keeping session alive: %v", err)
		ctx.pStatus = 3
		return
	}

	cmn.DebugMsg(cmn.DbgLvlDebug5, "Starting collecting XHR requests...")

	// Convert to Go structure
	xhrData, err := collectCDPRequests(ctx, 1000) // Let's cap them to 1000 entries (some site is extremely chatty and can lead to a very long time processing)
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlDebug5, "Error during XHR data collection: %v", xhrData)
		return
	}
	cmn.DebugMsg(cmn.DbgLvlDebug5, "XHR returned from collectCDPRequests\n")

	// Send a keep alive to the VDI
	err = KeepSessionAlive(ctx.wd)
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "keeping session alive: %v", err)
		ctx.pStatus = 3
	}

	// Store data in PageInfo
	xhr := map[string]any{"xhr": xhrData}
	pageInfo.ScrapedData = append(pageInfo.ScrapedData, xhr)
	cmn.DebugMsg(cmn.DbgLvlDebug5, "XHR Data Captured")

	// Debug output
	//jsonData, err := json.MarshalIndent(xhr, "", "  ")
	//if err != nil {
	//	cmn.DebugMsg(cmn.DbgLvlError, "marshalling XHR data to JSON: %v", err)
	//}
	//cmn.DebugMsg(cmn.DbgLvlDebug5, "XHR Data Captured: %s", jsonData)
}

// collectPageLogsIfEnabled applies the source/global collect_events gate at
// every browser-backed collection path before ingesting optional page logs.
func collectPageLogsIfEnabled(ctx *ProcessContext, pageInfo *PageInfo) {
	if ctx == nil || pageInfo == nil || !ctx.config.Crawler.CollectPageEvents {
		return
	}
	collectPageLogs(ctx, pageInfo)
}

// Collects the page logs from the browser
func collectPageLogs(ctx *ProcessContext, pageInfo *PageInfo) {
	logs, ok := ctx.performanceLogSnapshot()
	if !ok {
		cmn.DebugMsg(cmn.DbgLvlError, "Failed to retrieve performance logs")
		return
	}

	for _, entry := range logs {
		var log PerformanceLogEntry
		err := json.Unmarshal([]byte(entry.Message), &log)
		if err != nil {
			cmn.DebugMsg(cmn.DbgLvlError, "Failed to parse log entry: %v", err)
			continue
		}
		if len(log.Message.Params.ResponseInfo.URL) > 0 {
			pageInfo.PerfInfo.LogEntries = append(pageInfo.PerfInfo.LogEntries, log)
		}
	}
}

// Collects the performance metrics logs from the browser
func retrieveNavigationMetrics(wd *vdi.WebDriver) (map[string]interface{}, error) {
	// Retrieve Navigation Timing metrics
	navigationTimingScript := `
		var timing = window.performance.timing;
		var metrics = {
			"dns_lookup": timing.domainLookupEnd - timing.domainLookupStart,
			"tcp_connection": timing.connectEnd - timing.connectStart,
			"time_to_first_byte": timing.responseStart - timing.requestStart,
			"content_load": timing.domContentLoadedEventEnd - timing.navigationStart,
			"page_load": timing.loadEventEnd - timing.navigationStart
		};
		return metrics;
	`

	// Execute JavaScript and retrieve metrics
	result, err := (*wd).ExecuteScript(navigationTimingScript, nil)
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "executing script: %v", err)
		return nil, err
	}

	// Convert the result to a map for easier processing
	metrics, ok := result.(map[string]interface{})
	if !ok {
		cmn.DebugMsg(cmn.DbgLvlError, "Failed to parse navigation timing metrics")
		return nil, errors.New("failed to parse navigation timing metrics")
	}

	return metrics, nil
}

func addXHRHook(wd *vdi.WebDriver) error {
	if wd == nil {
		return errors.New("WebDriver is nil")
	}
	cmn.DebugMsg(cmn.DbgLvlDebug4, "[DEBUG-addXHRHook] Adding XHR Hook to WebDriver...")

	script := `
		(function() {
			if (window.__XCAP_HOOK__) return;
			window.__XCAP_HOOK__ = true;
			window.__XCAP_LOG__ = [];

			console.log("[XCAP] Hook activated.");

			// Obfuscate function names
			const _originalFetch = window.fetch;
			window.fetch = async function(..._args) {
				const [_url, _options] = _args;
				let _method = _options?.method || "GET";
				let _headers = _options?.headers || {};
				let _body = _options?.body || null;

				const _logEntry = {
					t: "fetch",
					u: _url,
					m: _method,
					h: _headers,
					b: _body
				};

				console.log("[XCAP] Fetch Request:", _logEntry);

				try {
					const _resp = await _originalFetch(..._args);
					_logEntry.s = _resp.status;
					_logEntry.rh = Object.fromEntries(_resp.headers.entries());

					window.__XCAP_LOG__.push(_logEntry);
					console.log("[XCAP] Fetch Response:", _logEntry);
					return _resp;
				} catch (_err) {
					_logEntry.err = "Error: " + _err.message;
					window.__XCAP_LOG__.push(_logEntry);
					console.log("[XCAP] Fetch Error:", _logEntry);
					throw _err;
				}
			};

			// Obfuscate XMLHttpRequest Hook
			const _originalXHR = window.XMLHttpRequest;
			window.XMLHttpRequest = function() {
				const _xhr = new _originalXHR();
				let _requestData = null;
				let _requestHeaders = {};

				_xhr.open = function(_method, _url) {
					this._u = _url;
					this._m = _method;
					_originalXHR.prototype.open.apply(this, arguments);
				};

				_xhr.setRequestHeader = function(_h, _v) {
					_requestHeaders[_h] = _v;
					_originalXHR.prototype.setRequestHeader.apply(this, arguments);
				};

				_xhr.send = function(_body) {
					_requestData = _body;
					_originalXHR.prototype.send.apply(this, arguments);
				};

				_xhr.onreadystatechange = function() {
					if (_xhr.readyState === 4) {
						const _logEntry = {
							t: "xhr",
							u: this._u,
							m: this._m,
							h: _requestHeaders,
							b: _requestData,
							s: _xhr.status
						};

						window.__XCAP_LOG__.push(_logEntry);
						console.log("[XCAP] XHR Response:", _logEntry);
					}
				};

				return _xhr;
			};
		})();
	`
	_, err := (*wd).ExecuteScript(script, nil)
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "Failed to inject XHR Hook: %v", err)
	}
	return err
}

func getCDPDelay(cfg cfg.Config) int {
	if cfg.Crawler.CDPDelay < 0 {
		return 0
	}
	return cfg.Crawler.CDPDelay
}

func enableCDPNetworkLogging(wd vdi.WebDriver, cdpDelay int) error {
	// Enable full network tracking (includes POST bodies)
	maxPostDataSize := -1
	err := vdi.EnableNetwork(wd, cdpDelay, &maxPostDataSize)
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "Failed to enable Network domain: %v", err)
		return err
	}

	// Disable caching to prevent early response disposal
	err = vdi.SetCacheDisabled(wd, cdpDelay, true)
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "Failed to disable cache: %v", err)
	}

	// Capture Service Worker Requests
	err = vdi.EnableServiceWorker(wd, cdpDelay)
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "Failed to enable Service Worker capture: %v", err)
	}

	// Capture ALL frames
	err = vdi.SetTargetAutoAttach(wd, cdpDelay, true, false, true)
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "Failed to enable iframe logging: %v", err)
	}

	// Enable Log domain
	err = vdi.EnableLog(wd, cdpDelay)
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "Failed to enable Log domain: %v", err)
		return err
	}

	// Enable Page Events (for iframe tracking)
	err = vdi.EnablePage(wd, cdpDelay)
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "Failed to enable Page domain: %v", err)
		return err
	}

	// Optimized delay to ensure all logging hooks are active
	time.Sleep(750 * time.Millisecond)

	cmn.DebugMsg(cmn.DbgLvlDebug5, "CDP Network logging enabled successfully.")
	return nil
}

// isDBSafeText returns false if the data cannot be stored
// as JSON/text in a DB.

// checkTextBytes returns false if the data cannot be stored
// as JSON/text in a DB.

func listenForCDPEvents(ctx context.Context, p *ProcessContext, wd vdi.WebDriver, collectedRequests *[]map[string]interface{}) {
	for {
		select {
		case <-ctx.Done():
			// Stop listening when context is cancelled
			cmn.DebugMsg(cmn.DbgLvlDebug5, "Stopping CDP event listener.")
			return
		default:
			// Fetch CDP Events
			// events can be polled through CDP Log domain if needed.
			p.getURLMutex.Lock()
			logs, ok := p.performanceLogSnapshot()
			p.getURLMutex.Unlock()
			if !ok {
				cmn.DebugMsg(cmn.DbgLvlError, "Failed to retrieve CDP events")
				time.Sleep(1 * time.Second) // backoff on failure
				continue
			}

			// Process Each Event
			for _, entry := range logs {
				var logEntry map[string]interface{}
				if err := json.Unmarshal([]byte(entry.Message), &logEntry); err != nil {
					cmn.DebugMsg(cmn.DbgLvlError, "Failed to parse log entry: %v", err)
					continue
				}
				message, ok := logEntry["message"].(map[string]interface{})
				if !ok {
					continue
				}

				method, ok := message["method"].(string)
				if !ok {
					continue
				}

				switch method {
				// Capture Request Events
				case "Network.requestWillBeSent":
					params := message["params"].(map[string]interface{})
					request := params["request"].(map[string]interface{})
					requestID, _ := params["requestId"].(string)
					url, _ := request["url"].(string)
					headers, _ := request["headers"].(map[string]interface{})
					methodType, _ := request["method"].(string)
					postData, _ := request["postData"].(string)
					contentType, _ := request["mimeType"].(string)
					if contentType == "" {
						contentType, _ = headers["content-type"].(string)
					}
					p.getURLMutex.Lock()
					postDataDecoded, detectedContentType := decodeBodyContent(wd, postData, false, url)
					p.getURLMutex.Unlock()
					if contentType == "" {
						contentType = detectedContentType
					}

					// Store Request Data
					*collectedRequests = append(*collectedRequests, map[string]interface{}{
						"object_type":          "request",
						"requestId":            requestID,
						"type":                 "http",
						"url":                  url,
						"method":               methodType,
						"headers":              headers,
						"request_body":         postDataDecoded,
						"request_content_type": contentType,
					})

				// Capture Response Metadata
				case "Network.responseReceived":
					params := message["params"].(map[string]interface{})
					response := params["response"].(map[string]interface{})
					requestID, _ := params["requestId"].(string)
					url, _ := response["url"].(string)
					headers, _ := response["headers"].(map[string]interface{})
					status, _ := response["status"].(float64)
					contentType, _ := response["mimeType"].(string)
					if contentType == "" {
						contentType, _ = headers["content-type"].(string)
					}
					postData, _ := response["body"].(string)
					p.getURLMutex.Lock()
					decodedPostData, detectedContentType := decodeBodyContent(wd, postData, false, "")
					p.getURLMutex.Unlock()
					if contentType == "" {
						contentType = detectedContentType
					}

					// Check if decodedPostData is DBSafeText
					if !isDBSafeText(decodedPostData) {
						decodedPostData = binaryDataOmitted
					}

					// Store Response Metadata
					for i := range *collectedRequests {
						if (*collectedRequests)[i]["requestId"] == requestID {
							(*collectedRequests)[i]["url"] = url
							(*collectedRequests)[i]["status"] = status
							(*collectedRequests)[i]["response_headers"] = headers
							(*collectedRequests)[i]["response_content_type"] = contentType
							(*collectedRequests)[i]["response_body"] = decodedPostData
							break
						}
					}

				// Capture Response Body When Fully Loaded
				case "Network.loadingFinished":
					params := message["params"].(map[string]interface{})
					requestID, _ := params["requestId"].(string)

					// Fetch Response Body
					p.getURLMutex.Lock()
					responseBody, isBase64 := fetchResponseBody(wd, getCDPDelay(p.config), requestID)
					p.getURLMutex.Unlock()
					if responseBody == "" {
						cmn.DebugMsg(cmn.DbgLvlDebug5, "⚠️ Failed to get response body for requestId %s", requestID)
						continue
					}

					// Decode Response Body (if Base64)
					p.getURLMutex.Lock()
					decodedBody, detectedType := decodeBodyContent(wd, responseBody, isBase64, "")
					p.getURLMutex.Unlock()

					// Check if decodedPostData is DBSafeText
					if !isDBSafeText(decodedBody) {
						decodedBody = binaryDataOmitted
					}

					// Store Response Body
					for i := range *collectedRequests {
						if (*collectedRequests)[i]["requestId"] == requestID {
							(*collectedRequests)[i]["response_body"] = decodedBody
							(*collectedRequests)[i]["response_type"] = detectedType
							break
						}
					}
				}
			}

			time.Sleep(250 * time.Millisecond) // Prevents 100% CPU usage
		}
	}
}

// StartCDPLogging starts CDP Logging
func StartCDPLogging(pCtx *ProcessContext) (context.CancelFunc, *[]map[string]interface{}) {
	// Store Collected Data
	var collectedRequests []map[string]interface{}

	wd := pCtx.wd

	// Create a Context with a Cancel Function
	ctx, cancel := context.WithCancel(context.Background())

	// Start Listening (Runs in a Goroutine)
	go listenForCDPEvents(ctx, pCtx, wd, &collectedRequests)

	// Return cancel function & collected data reference
	return cancel, &collectedRequests
}

func collectXHRLogs(ctx *ProcessContext, collectedResponses []map[string]interface{}, maxItems int) ([]map[string]interface{}, error) {
	cmn.DebugMsg(cmn.DbgLvlDebug5, "Collecting XHR logs...")
	wd := ctx.wd

	if wd == nil {
		return nil, errors.New("WebDriver is nil")
	}

	if ctx.VDIReturned {
		cmn.DebugMsg(cmn.DbgLvlError, "WebDriver session has already been returned.")
		return nil, nil
	}

	// Injected JavaScript to return the collected XHR logs
	script := "return window.__XCAP_LOG__ || [];"
	data, err := wd.ExecuteScript(script, nil)
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "Failed to retrieve injected XHR logs: %v", err)
		return nil, err
	}

	if data == nil {
		cmn.DebugMsg(cmn.DbgLvlError, "XHR log data is nil.")
		return nil, errors.New("XHR log data is nil")
	}

	// Convert XHR data into Go structs
	xhrData, ok := data.([]interface{})
	if !ok {
		cmn.DebugMsg(cmn.DbgLvlError, "Invalid XHR log format: %v", data)
		return nil, errors.New("invalid XHR log format")
	}
	if (maxItems > 0) && (len(xhrData) > maxItems) {
		cmn.DebugMsg(cmn.DbgLvlDebug5, "Trimming XHR logs to maxItems (%d).", maxItems)
		xhrData = xhrData[:maxItems] // Trim logs to maxItems
	}
	cmn.DebugMsg(cmn.DbgLvlDebug5, "XHR logs retrieved successfully (%d entries).", len(xhrData))

	var matchedXHR []map[string]interface{}
	for _, entry := range xhrData {
		if logEntry, ok := entry.(map[string]interface{}); ok {
			// Extract XHR request details
			method, _ := logEntry["m"].(string)
			url, _ := logEntry["u"].(string)
			status, _ := logEntry["s"].(float64)
			if method == "" || url == "" {
				continue
			}

			// Decode Request Body
			requestBody, _ := logEntry["b"].(string)
			decodedReqBody, detectedReqType := decodeBodyContent(wd, requestBody, false, url)

			// Try to find a matching response
			matched := false
			detectedType := ""
			var decodedRespBody interface{}
			for _, resp := range collectedResponses {
				respMethod, _ := resp["method"].(string)
				respURL, _ := resp["url"].(string)
				respStatus, _ := resp["status"].(float64)
				responseBody, _ := resp["response_body"].(string)
				decodedRespBody, detectedType = decodeBodyContent(wd, responseBody, false, "")

				// Check if decodedPostData is DBSafeText
				if !isDBSafeText(decodedRespBody) {
					decodedRespBody = binaryDataOmitted
				}

				// Match method, status, and normalized URL
				if (method == respMethod) &&
					(status == respStatus) &&
					(cmn.NormalizeURL(url) == cmn.NormalizeURL(respURL)) {
					// Merge request with response
					logEntry["response_body"] = decodedRespBody
					logEntry["response_content_type"] = detectedType
					matched = true
					break
				}
			}

			// Reformat the request entry
			headers, _ := logEntry["h"].(map[string]interface{})
			logEntry["object_type"] = "request"
			rType, _ := logEntry["t"].(string)
			logEntry["type"] = rType
			if logEntry["t"] != nil {
				delete(logEntry, "t")
			}
			logEntry["headers"] = headers
			if logEntry["h"] != nil {
				delete(logEntry, "h")
			}
			logEntry["method"] = method
			delete(logEntry, "m")
			logEntry["url"] = url
			delete(logEntry, "u")
			logEntry["status"] = status
			delete(logEntry, "s")
			if logEntry["b"] != nil {
				delete(logEntry, "b")
			}
			logEntry["request_body"] = decodedReqBody
			logEntry["request_content_type"] = detectedReqType

			// If no response was found, add the request without response
			if !matched {
				logEntry["response_body"] = ""
				logEntry["response_content_type"] = TextEmptyType
			}

			// Append to matched XHR logs
			matchedXHR = append(matchedXHR, logEntry)
		}
	}

	// Debugging Output
	if len(matchedXHR) == 0 {
		cmn.DebugMsg(cmn.DbgLvlDebug5, "No matched XHR requests captured!")
	} else {
		cmn.DebugMsg(cmn.DbgLvlDebug5, "Matched JavaScript Fetch/XHR Requests with Responses: %v", matchedXHR)
	}
	cmn.DebugMsg(cmn.DbgLvlDebug5, "XHR logs collected successfully.")
	return matchedXHR, nil
}

// Collect All Requests
func collectCDPRequests(ctx *ProcessContext, maxItems int) ([]map[string]interface{}, error) {
	if err := ctx.requireSessionCommand(); err != nil {
		return nil, err
	}
	cmn.DebugMsg(cmn.DbgLvlDebug5, "Collecting request logs...")
	const (
		rbee = "http://127.0.0.1:3000/v1/rb"
	)
	wd := ctx.wd

	if wd == nil {
		return nil, errors.New("WebDriver is nil")
	}

	if ctx.VDIReturned {
		cmn.DebugMsg(cmn.DbgLvlError, "WebDriver session has already been returned.")
		return nil, nil
	}

	// Send a Keep alive
	err := KeepSessionAlive(wd)
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "[BROWSER-LOGS] Failed to keep session alive: %v", err)
		ctx.pStatus = 3
		return nil, err
	}

	// Fetch Performance Logs
	logs, ok := ctx.performanceLogSnapshot()
	if !ok {
		cmn.DebugMsg(cmn.DbgLvlError, "[BROWSER-LOGS] Failed to retrieve performance logs")
		return nil, errors.New("Failed to retrieve performance logs")
	}
	cmn.DebugMsg(cmn.DbgLvlDebug5, "[BROWSER-LOGS] Performance logs retrieved successfully (%d entries).", len(logs))

	if (maxItems > 0) && (len(logs) > maxItems) {
		cmn.DebugMsg(cmn.DbgLvlDebug5, "[BROWSER-LOGS] Trimming logs to maxItems (%d).", maxItems)
		logs = logs[:maxItems] // Trim logs to maxItems
	}

	var collectedRequests []map[string]any
	var collectedResponses []map[string]any
	responseBodies := make(map[string]any) // Store response metadata

	// Process logs
	totalLogs := len(logs)
	for i, entry := range logs {
		var logEntry map[string]any
		if (i % 100) == 0 {
			if ctx.RefreshCrawlingTimer != nil {
				ctx.RefreshCrawlingTimer() // Refresh crawling timer
			}
			err = KeepSessionAlive(wd)
			if err != nil {
				cmn.DebugMsg(cmn.DbgLvlError, "[BROWSER-LOGS] Failed to keep session alive: %v", err)
				ctx.pStatus = 3
				return collectedRequests, err
			}
		}

		if err := json.Unmarshal([]byte(entry.Message), &logEntry); err != nil {
			cmn.DebugMsg(cmn.DbgLvlError, "[BROWSER-LOGS] Failed to parse log entry: %v", err)
			continue
		}

		// Extract method
		message, ok := logEntry["message"].(map[string]interface{})
		if !ok {
			continue
		}
		method, ok := message["method"].(string)
		if !ok {
			continue
		}

		// Capture Requests
		if method == "Network.requestWillBeSent" {
			request := extractRequest(ctx, message)
			if request == nil {
				continue
			}
			url, _ := request["url"].(string)
			if url == rbee {
				// Skip unwanted request and do NOT add it to tracking map
				continue
			}
			collectedRequests = append(collectedRequests, request)
			reqID, _ := request["requestId"].(string)
			if reqID == "" {
				continue
			}
			responseBodies[reqID] = request
		}

		// Capture Responses (Metadata Only)
		if method == "Network.responseReceived" {
			storeResponseMetadata(ctx, message, responseBodies, &collectedResponses)
		}
		cmn.DebugMsg(cmn.DbgLvlDebug5, "[BROWSER-LOGS] Processed log entry %d/%d: %s", i+1, totalLogs, method)
	}
	cmn.DebugMsg(cmn.DbgLvlDebug5, "[BROWSER-LOGS] Collected %d requests and %d responses.", len(collectedRequests), len(collectedResponses))

	// Fetch Response Bodies & Attach Them
	collectResponses(ctx, responseBodies)

	// Collect XHR logs
	xhrLogs, err := collectXHRLogs(ctx, collectedResponses, maxItems)
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "Failed to collect XHR logs: %v", err)
		return collectedRequests, err
	}

	// Append XHR logs to the network logs
	collectedRequests = append(collectedRequests, xhrLogs...)
	cmn.DebugMsg(cmn.DbgLvlDebug5, "Request logs collection completed.")

	// Filter out all unwanted requests
	filteredRequests := make([]map[string]interface{}, 0)
	if len(ctx.config.Crawler.FilterXHR) == 0 {
		return collectedRequests, nil
	}
	cmn.DebugMsg(cmn.DbgLvlDebug5, "Filtering logs collection... %d requests to filter.", len(collectedRequests))
	for i := 0; i < len(collectedRequests); i++ {
		if collectedRequests[i] == nil {
			continue
		}
		url, _ := collectedRequests[i]["url"].(string)
		if url == rbee { // remove requests to Rbee
			continue
		}
		rct, _ := collectedRequests[i]["request_content_type"].(string)
		rst, _ := collectedRequests[i]["response_content_type"].(string)
		rctFCheck := filterXHRRequests(ctx, rct)
		rstFCheck := filterXHRRequests(ctx, rst)
		if (rctFCheck && rstFCheck) ||
			(rct == ErrUnknownContentType && rstFCheck) ||
			(rctFCheck && rst == ErrUnknownContentType) ||
			(rct == TextEmptyType && rstFCheck) ||
			(rctFCheck && rst == TextEmptyType) {
			continue
		}
		filteredRequests = append(filteredRequests, collectedRequests[i])
		cmn.DebugMsg(cmn.DbgLvlDebug5, "Filtered Request: %s %s", collectedRequests[i]["method"], collectedRequests[i]["url"])
	}
	cmn.DebugMsg(cmn.DbgLvlDebug5, "Filtering logs collection completed.")

	// Return all collected requests (with response bodies inside)
	return filteredRequests, nil
}

// FilterXHRRequests returns true if the detectedType is in the list of filtered XHR types
func filterXHRRequests(ctx *ProcessContext, detectedType string) bool {
	if len(ctx.config.Crawler.FilterXHR) == 0 || detectedType == "" {
		return false
	}
	// Filter XHR Responses
	for i := 0; i < len(ctx.config.Crawler.FilterXHR); i++ {
		if detectedType == strings.ToLower(strings.TrimSpace(ctx.config.Crawler.FilterXHR[i])) {
			return true
		}
	}

	err := KeepSessionAlive(ctx.wd)
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "Failed to keep session alive: %v", err)
		ctx.pStatus = 3
	}
	return false
}

// Extract Request Data
func extractRequest(ctx *ProcessContext, message map[string]interface{}) map[string]interface{} {
	params := message["params"].(map[string]interface{})
	request := params["request"].(map[string]interface{})
	requestID, _ := params["requestId"].(string)
	url, _ := request["url"].(string)
	headers, _ := request["headers"].(map[string]interface{})
	contentType, _ := headers["Content-Type"].(string)
	methodType, _ := request["method"].(string)
	postData, _ := request["postData"].(string)
	postDataDecoded, detectedType := decodeBodyContent(ctx.wd, postData, false, url)
	if contentType == "" {
		contentType = detectedType
	}

	return map[string]interface{}{
		"object_type":           "request",
		"object_content_type":   contentType,
		"requestId":             requestID,
		"type":                  "http",
		"url":                   url,
		"method":                methodType,
		"headers":               headers,
		"request_body":          postDataDecoded,
		"request_content_type":  detectedType,
		"response_body":         "",            // Placeholder for response
		"response_content_type": TextEmptyType, // Placeholder for response
	}
}

// Store Response Metadata (For Later Retrieval)
func storeResponseMetadata(ctx *ProcessContext, message map[string]interface{}, responseBodies map[string]interface{}, collectedResponses *[]map[string]interface{}) {
	params := message["params"].(map[string]interface{})
	response, _ := params["response"].(map[string]interface{})
	requestID, _ := params["requestId"].(string)
	headers, _ := response["headers"].(map[string]interface{})
	contentType, _ := headers["Content-Type"].(string)
	url, _ := response["url"].(string)
	respType, _ := response["type"].(string)
	status, _ := response["status"].(float64)
	respBody, _ := response["body"].(string)
	respBodyDecoded, detectedType := decodeBodyContent(ctx.wd, respBody, false, "")
	if contentType == "" {
		contentType = detectedType
	}

	// Check if decodedPostData is DBSafeText
	if !isDBSafeText(respBodyDecoded) {
		respBodyDecoded = binaryDataOmitted
	}

	// add to collectedResponses
	*collectedResponses = append(*collectedResponses, map[string]interface{}{
		"object_type":           "response",
		"requestId":             requestID,
		"type":                  respType,
		"url":                   url,
		"status":                status,
		"headers":               headers,
		"response_body":         respBodyDecoded,
		"response_content_type": detectedType,
	})

	// Check if we already have a request stored for this response
	if request, exists := responseBodies[requestID]; exists {
		requestMap := request.(map[string]interface{})
		requestMap["response_content_type"] = contentType
	}
}

// Fetch & Attach Response Bodies
func collectResponses(ctx *ProcessContext, responseBodies map[string]any) {
	cmn.DebugMsg(cmn.DbgLvlDebug5, "Collecting response bodies...")
	wd := ctx.wd
	// Fetch Response Bodies
	for requestID, request := range responseBodies {
		time.Sleep(100 * time.Millisecond) // Small delay
		if ctx.RefreshCrawlingTimer != nil {
			ctx.RefreshCrawlingTimer() // Refresh crawling timer
		}
		err := KeepSessionAlive(wd)
		if err != nil {
			cmn.DebugMsg(cmn.DbgLvlError, "Failed to keep session alive: %v", err)
			return
		}

		// Fetch Response Body
		body, isBase64 := fetchResponseBody(wd, getCDPDelay(ctx.config), requestID)

		// Decode if necessary
		decodedBody, detectedType := decodeBodyContent(wd, body, isBase64, "")

		// Check if decodedPostData is DBSafeText
		if !isDBSafeText(decodedBody) {
			decodedBody = binaryDataOmitted
		}

		// Store response body inside the original request
		requestMap := request.(map[string]interface{})
		requestMap["response_body"] = decodedBody
		requestMap["response_content_type"] = detectedType
	}
}

// Fetch Response Body from ChromeDP
func fetchResponseBody(wd vdi.WebDriver, cdpDelay int, requestID string) (string, bool) {
	cmn.DebugMsg(cmn.DbgLvlDebug5, "Fetching response body for requestId: %s", requestID)
	// Try fetching response body (Retry if empty)
	var err error
	for i := 0; i < 5; i++ { // Retry up to 3 times
		body, isBase64, err := vdi.GetResponseBody(wd, cdpDelay, requestID)
		if err == nil {
			return body, isBase64
		}
		time.Sleep(200 * time.Millisecond) // Wait before retrying
	}

	err = KeepSessionAlive(wd)
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "Failed to keep session alive: %v", err)
		return "", false
	}
	return "", false
}

// Decode Base64 & Parse JSON Responses
func decodeBodyContent(wd vdi.WebDriver, body string, isBase64 bool, url string) (interface{}, string) {
	cmn.DebugMsg(cmn.DbgLvlDebug5, "Decoding body content...")
	// Decode Base64 if needed
	if isBase64 {
		decoded, err := base64.StdEncoding.DecodeString(body)
		if err == nil {
			body = string(decoded)
		} else {
			cmn.DebugMsg(cmn.DbgLvlDebug5, "Failed to decode Base64 body: %v", err)
		}
	}

	// Create a copy of body we can manipulate
	bodyStr := body

	bodyStr = removeAntiXSSIHeaders(bodyStr)

	// Detect Content Type
	detectedContentType := detectContentType(bodyStr, url, wd)

	if detectedContentType == XMLType2 || detectedContentType == XMLType1 {
		cmn.DebugMsg(cmn.DbgLvlDebug5, "Detected XML content type: %s", detectedContentType)
		// Attempt to parse as XML
		xmlBody, err := xmlToJSON(bodyStr)
		if err != nil {
			return body, XMLType1
		}
		// Convert XML interface{} to string
		xmlBodyStr, err := json.MarshalIndent(xmlBody, "", "  ")
		if err == nil {
			bodyStr = string(xmlBodyStr)
			if detectedContentType != XMLType1 {
				detectedContentType = XMLType1
			}
		}

		err = KeepSessionAlive(wd)
		if err != nil {
			cmn.DebugMsg(cmn.DbgLvlError, "Failed to keep session alive: %v", err)
			return body, detectedContentType
		}
	}

	if detectedContentType == HTMLType {
		cmn.DebugMsg(cmn.DbgLvlDebug5, "Detected HTML content type: %s", detectedContentType)
		// attempt to convert HTML to JSON
		doc, err := gohtml.Parse(strings.NewReader(bodyStr))
		if err != nil {
			return body, detectedContentType
		}
		processedData := scraper.ExtractHTMLData(doc)
		jsonBody, _ := json.MarshalIndent(processedData, "", "  ")
		bodyStr = string(jsonBody)

		err = KeepSessionAlive(wd)
		if err != nil {
			cmn.DebugMsg(cmn.DbgLvlError, "Failed to keep session alive: %v", err)
			return body, detectedContentType
		}
	}

	// Attempt to parse and, when possible, repair JSON even without a
	// Content-Type header. Top-level arrays and scalar JSON values are valid too.
	if jsonBody, ok := decodeJSONDocument(bodyStr); ok {
		cmn.DebugMsg(cmn.DbgLvlDebug5, "Detected JSON content type: %s", detectedContentType)
		jsonBody = deepConvertJSON(jsonBody)
		if detectedContentType != HTMLType {
			detectedContentType = JSONType
		}

		if err := KeepSessionAlive(wd); err != nil {
			cmn.DebugMsg(cmn.DbgLvlError, "Failed to keep session alive: %v", err)
		}
		return jsonBody, detectedContentType
	}

	// Return raw body if not JSON
	return body, detectedContentType
}

func removeAntiXSSIHeaders(bodyStr string) string {
	// Trim whitespace
	body := strings.TrimSpace(bodyStr)
	if body == "" {
		return body
	}

	// Strip potential anti-XSSI prefixes
	body = strings.TrimPrefix(body, "for (;;);")
	body = strings.TrimPrefix(body, "while(1);")
	body = strings.TrimPrefix(body, "\"use strict\";")

	// Remove potential JSON prefix
	if strings.HasPrefix(body, "J{") {
		body = strings.TrimPrefix(body, "J")
	}

	return body
}

func deepConvertJSONFields(data map[string]interface{}) map[string]interface{} {
	for key, value := range data {
		// If the value is a string, check if it contains JSON
		if strVal, ok := value.(string); ok {
			strVal = html.UnescapeString(strVal)

			strVal = removeAntiXSSIHeaders(strVal)

			// Detect XML inside JSON fields
			if strings.HasPrefix(strVal, "<?xml") {
				xmlParsed, err := xmlToJSON(strVal)
				if err == nil {
					data[key] = xmlParsed // Store structured JSON, not a string!
					continue
				}
			}

			if nestedJSON, ok := decodeJSONDocument(strVal); ok {
				// If parsing succeeds, store the converted JSON structure
				data[key] = deepConvertJSON(nestedJSON)
			}
		} else if nestedMap, ok := value.(map[string]interface{}); ok {
			// Recursively process nested maps
			data[key] = deepConvertJSONFields(nestedMap)
		} else if nestedArray, ok := value.([]interface{}); ok {
			// Recursively process arrays, including nested arrays and values
			// embedded as JSON strings.
			for i, item := range nestedArray {
				switch typed := item.(type) {
				case map[string]interface{}:
					nestedArray[i] = deepConvertJSONFields(typed)
				case []interface{}:
					nestedArray[i] = deepConvertJSON(typed)
				case string:
					if arrayJSON, ok := decodeJSONDocument(typed); ok {
						nestedArray[i] = deepConvertJSON(arrayJSON)
					}
				}
			}
			data[key] = nestedArray
		}
	}
	return data
}

// Helper function to deeply process JSON-converted values
func deepConvertJSON(value interface{}) interface{} {
	switch v := value.(type) {
	case map[string]interface{}:
		return deepConvertJSONFields(v) // Recursively process nested objects
	case []interface{}:
		for i, item := range v {
			v[i] = deepConvertJSON(item) // Recursively process array elements
		}
		return v
	default:
		return v // Return the original value if it's not JSON
	}
}

// Page extraction helpers -----------------------------------------------------

func looksLikeHTML(body []byte) bool {
	s := strings.ToLower(strings.TrimSpace(string(body)))
	if strings.Contains(s, "<html") ||
		strings.Contains(s, "<!doctype html") ||
		strings.Contains(s, "<head") ||
		strings.Contains(s, "<body") {
		return true
	}
	return false
}

const maxSniffBytes = 512

func sniffHTML(body []byte) bool {
	if len(body) > maxSniffBytes {
		body = body[:maxSniffBytes]
	}

	// Trim leading whitespace and BOM
	b := bytes.TrimLeft(body, "\x00\x09\x0a\x0d\x20")

	lb := bytes.ToLower(b)

	// Strong HTML signals
	if bytes.HasPrefix(lb, []byte("<!doctype html")) {
		return true
	}

	// Tag-based heuristics
	htmlMarkers := [][]byte{
		[]byte("<html"),
		[]byte("<head"),
		[]byte("<body"),
		[]byte("<meta charset"),
	}

	for _, m := range htmlMarkers {
		if bytes.Contains(lb, m) {
			return true
		}
	}

	return false
}

func docTypeIsHTML(mime string) bool {
	if strings.TrimSpace(mime) == "" {
		return false
	}

	const (
		mimeHTML = "text/html"
	)

	mimeTmp := strings.ToLower(strings.TrimSpace(strings.Split(mime, ";")[0]))

	if mimeTmp != "" {
		mime = mimeTmp
	} else {
		mime = strings.ToLower(strings.TrimSpace(mime))
	}

	if mime == mimeHTML ||
		mime == "application/html" ||
		mime == "text/htm" ||
		mime == "text/xhtml" ||
		mime == "text/html5" ||
		mime == "application/html5" ||
		mime == "text/plain" ||
		mime == "text/css" ||
		mime == "application/xhtml+xml" {
		return true
	}

	// XHTML incorrectly served as XML
	if mime == "text/xml" || mime == "application/xml" {
		// Heuristic: treat as XHTML or HTML only if file extension or content later confirms it
		// Returning false here is safer unless you run a content sniffer.
		return false
	}

	// Some dynamic pages sent as generic types
	if mime == "application/x-httpd-php" ||
		mime == "application/x-php" {
		// Usually returns HTML output
		return true
	}

	return false
}

// extractPageInfo is responsible for extracting information from a collected page.
// In the future we may want to expand this function to extract more information
// from the page, such as images, videos, etc. and do a better job at screen scraping.
func extractPageInfo(webPage *vdi.WebDriver, ctx *ProcessContext, docType string, PageCache *PageInfo) error {
	if ctx != nil {
		if err := ctx.checkCrawlFence(); err != nil {
			return err
		}
		if err := ctx.requireSessionCommand(); err != nil {
			return err
		}
	}
	if ctx.VDIReturned {
		// If the VDI session is returned, stop the process
		return nil
	}

	currentURL, err := (*webPage).CurrentURL()
	if err != nil {
		currentURL = PageCache.URL
	}
	currentURL = strings.TrimSpace(currentURL)

	// Detect Object Type
	objType := docType
	title := currentURL
	summary := ""
	bodyText := ""
	htmlContent := ""
	metaTags := []MetaTag{}
	scrapedList := []ScrapedItem{}
	detectedLang := ""

	// Copy the current webPage object
	webPageCopy := *webPage
	htmlContentTest, _ := webPageCopy.PageSource()

	// Get the HTML content of the page
	if docTypeIsHTML(objType) || (strings.TrimSpace((docType)) == "") || (sniffHTML([]byte(htmlContentTest))) {
		// Get the HTML content
		htmlContent, _ = webPageCopy.PageSource()
		doc, err := goquery.NewDocumentFromReader(strings.NewReader(htmlContent))
		if err != nil {
			cmn.DebugMsg(cmn.DbgLvlError, "loading HTML content, during Page Info Extraction: %v", err)
			return err
		}

		// Run scraping rules if any
		var scrapedData string
		var url string
		url, err = (*webPage).CurrentURL()
		if err == nil {
			scrapedData, err = processScrapingRules(&webPageCopy, ctx, url, PageCache)
			if err != nil {
				if strings.Contains(err.Error(), errCriticalError) {
					return err
				}
			}
		}
		if scrapedData != "" {
			scrapedData = cmn.SanitizeJSON(scrapedData)
			// put ScrapedData into a map preserving numerical tokens
			scrapedMap, decodeErr := decodeJSONObject([]byte(scrapedData))
			if decodeErr != nil {
				cmn.DebugMsg(cmn.DbgLvlDebug3, "[DEBUG-ExtractPageInfo] Discovered some JSON impurities while unmarshalling scraped data: '%v', full data: %v, so removing impurities", decodeErr, scrapedData)
				// Try to remove impurities from the scraped data
				scrapedData = removeImpurities(scrapedData)
				scrapedMap, decodeErr = decodeJSONObject([]byte(scrapedData))
				if decodeErr != nil {
					cmn.DebugMsg(cmn.DbgLvlError, "unmarshalling scraped data: %v, full data: %v", decodeErr, scrapedData)
					scrapedMap = make(map[string]interface{})
				}
			}

			// append the map to the list
			scrapedList = append(scrapedList, scrapedMap)
			ctx.Status.TotalScraped.Add(1)
		}
		cmn.DebugMsg(cmn.DbgLvlDebug3, "[DEBUG-ExtractPageInfo] Scraped Data (JSON): %v", scrapedList)

		// Get the title of the page (if any)
		titleTmp, _ := webPageCopy.Title()
		titleTmp = strings.TrimSpace(titleTmp)
		if titleTmp == "" {
			// Try to get the title from the <title> tag
			titleTmp = strings.TrimSpace(doc.Find("title").Text())
		}
		if titleTmp == "" {
			var titleRegex = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
			// Last-resort extraction: regex over raw HTML (handles broken DOM snapshots)
			rawTitle := ""
			if m := titleRegex.FindStringSubmatch(htmlContent); len(m) > 1 {
				rawTitle = strings.TrimSpace(html.UnescapeString(m[1]))
			}
			if rawTitle != "" {
				titleTmp = rawTitle
			}
		}
		if titleTmp == "" {
			val, _ := webPageCopy.ExecuteScript("return document.title", nil)
			if val != nil {
				titleTmpJS := strings.TrimSpace(fmt.Sprintf("%v", val))
				if (titleTmpJS != "") && (titleTmpJS != "null") && (titleTmpJS != "undefined") && (titleTmpJS != "<nil>") {
					titleTmp = titleTmpJS
				}
			}
		}
		if titleTmp != "" {
			title = titleTmp
		} else {
			// Try to check if a page has an h1 tag and use it as title
			h1Text := strings.TrimSpace(doc.Find("h1").First().Text())
			if h1Text != "" {
				title = h1Text
			} else {
				// Try to search for an h2 tag instead
				h2Text := strings.TrimSpace(doc.Find("h2").First().Text())
				if h2Text != "" {
					title = h2Text
				}
			}
		}

		// Extract lang
		detectedLang = detectLang(*webPage)

		// To get the summary, we extract the content of the "description" meta tag
		// if description tag is not found, we extract the content of og:description tag
		// if og:description tag is not found, we extract the content of twitter:description tag
		// if none of the above tags are found, we extract the first 200 characters of the body text
		tmp := doc.Find("meta[name=description]").AttrOr("content", "")
		if strings.TrimSpace(tmp) == "" {
			tmp = doc.Find("meta[property=og:description]").AttrOr("content", "")
		}
		if strings.TrimSpace(tmp) == "" {
			tmp = doc.Find("meta[name=twitter:description]").AttrOr("content", "")
		}
		if strings.TrimSpace(tmp) != "" {
			summary = tmp
		}

		// copy doc to avoid modifying the original
		docCopy := doc.Clone()
		// remove script tags
		docCopy.Find("script").Each(func(_ int, s *goquery.Selection) {
			s.Remove()
		})
		bodyText = docCopy.Find("body").Text()
		// transform tabs into spaces
		bodyText = strings.ReplaceAll(bodyText, "\t", " ")
		// remove excessive spaces in bodyText
		bodyText = strings.Join(strings.Fields(bodyText), " ")
		if strings.TrimSpace(summary) == "" {
			// If we don't have a summary, extract the first 200 characters of the body text
			summary = bodyText
			if len(summary) > 200 {
				summary = summary[:200]
			}
		}
		// Clear docCopy
		docCopy = nil

		if ctx.config.Crawler.CollectMetaTags {
			// Extract meta tags from the document
			metaTags = extractMetaTags(doc)
		}
	} else {
		if ctx != nil {
			// Download the non-HTML web object and store it in the database.
			// This is a real browser navigation and must pass the same core
			// document validation and failure diagnostics as any other page.
			ctx.beginPageNavigationEvidence()
			if err := getWithTimeout(ctx.crawlContext(), webPage, currentURL, 45*time.Second); err != nil {
				if errors.Is(err, browser.ErrNavigationUncertain) {
					ctx.quarantineUncertainNavigation("non-HTML download outcome uncertain", err)
					wrapped := fmt.Errorf("%s non-HTML web object download outcome uncertain for %s: %w", errCriticalError, currentURL, err)
					return ctx.pageFailure(FailureNavigationUncertain, "non_html_download", currentURL, currentURL, 0, "", wrapped)
				}
				ctx.captureFailedNavigationOutcome(currentURL, err, urlPurposePage)
				return ctx.pageFailure(FailureNavigation, "non_html_download", currentURL, currentURL, 0, "", err)
			}
			if navErr := ctx.validateNavigatedDocument(currentURL, currentURL, urlPurposePage, 0); navErr != nil {
				return navErr
			}
			(*PageCache).DocumentOutcome = ctx.currentDocumentOutcomeSnapshot()
		} else if err := (*webPage).Get(currentURL); err != nil {
			cmn.DebugMsg(cmn.DbgLvlError, "Failed to download web object: %v", err)
		}
	}

	// Final step: if Title is still empty then use the first 255 characters of the summary if that if not empty itself
	if strings.TrimSpace(title) == "" {
		if strings.TrimSpace(summary) != "" {
			if len(summary) > 255 {
				title = summary[:255]
			} else {
				title = summary
			}
		}
	}

	// Update the PageInfo object
	(*PageCache).Title = title
	(*PageCache).Summary = summary
	(*PageCache).BodyText = bodyText
	(*PageCache).HTML = htmlContent
	(*PageCache).MetaTags = metaTags
	(*PageCache).DetectedLang = detectedLang
	(*PageCache).DetectedType = objType
	// ScrapedData is not empty, so we need to "merge" it with the existing ScrapedData in PageCache
	(*PageCache).ScrapedData = append((*PageCache).ScrapedData, scrapedList...)

	return nil
}

// removeImpurities removes invalid JSON characters from a string, avoiding sequences like ",," or ",false,"
func removeImpurities(s string) string {
	var result strings.Builder
	quotes := false
	escape := false
	prevComma := false
	for _, r := range s {
		if escape {
			result.WriteRune(r)
			escape = false
			continue
		}
		if r == '\\' {
			escape = true
			result.WriteRune(r)
			continue
		}
		if r == '"' {
			quotes = !quotes
			result.WriteRune(r)
			prevComma = false
			continue
		}
		if quotes {
			result.WriteRune(r)
			continue
		}
		if r == ',' {
			if prevComma {
				continue
			}
			result.WriteRune(r)
			prevComma = true
			continue
		}
		if strings.ContainsRune("[]{}:truefalsenull0123456789", r) || unicode.IsSpace(r) {
			result.WriteRune(r)
			prevComma = false
			continue
		}
	}
	return result.String()
}

func detectLang(wd vdi.WebDriver) string {
	var lang string
	var err error
	html, err := wd.FindElement(vdi.ByXPATH, "/html")
	if err == nil {
		lang, err = html.GetAttribute("lang")
		if err != nil {
			lang = ""
		}
	}
	if lang == "" {
		bodyHTML, err := wd.FindElement(vdi.ByTagName, "body")
		if err != nil {
			cmn.DebugMsg(cmn.DbgLvlError, "retrieving text: %v", err)
			return "unknown"
		}
		bodyText, _ := bodyHTML.Text()
		info := whatlanggo.Detect(bodyText)
		lang = whatlanggo.LangToString(info.Lang)
		if lang != "" {
			lang = convertLangStrToLangCode(lang)
		}
	}
	cmn.DebugMsg(cmn.DbgLvlDebug3, "Language detected: %s", lang)
	return lang
}

func convertLangStrToLangCode(lang string) string {
	lng := strings.TrimSpace(strings.ToLower(lang))
	lng = langMap[lng]
	return lng
}

// inferDocumentType returns the document type based on the file extension
func inferDocumentType(url string, wd *vdi.WebDriver) string {
	// Try to infer the document type from the page content
	if (wd != nil) && (*wd != nil) {
		doc, err := (*wd).PageSource()
		if err == nil {
			if looksLikeHTML([]byte(doc)) {
				return "text/html"
			}
		}
	}

	// Try to infer the document type from the file extension
	extension := strings.TrimSpace(strings.ToLower(filepath.Ext(url)))
	if extension != "" {
		if docType, ok := docTypeMap[extension]; ok {
			return strings.ToLower(strings.TrimSpace(docType))
		}
	}

	// If the extension is not recognized, try to infer the document type from the content type
	script := `return document.contentType;`
	contentType, err := (*wd).ExecuteScript(script, nil)
	if err != nil {
		return "UNKNOWN"
	}
	return strings.ToLower(strings.TrimSpace(contentType.(string)))
}

// extractMetaTags is a function that extracts meta tags from a goquery.Document.
// It iterates over each "meta" element in the document and retrieves the "name" and "content" attributes.
// The extracted meta tags are stored in a []MetaTag, where the "name" attribute is the key and the "content" attribute is the value.
// The function returns the slice of extracted meta tags.
func extractMetaTags(doc *goquery.Document) []MetaTag {
	var metaTags []MetaTag
	doc.Find("meta").Each(func(_ int, s *goquery.Selection) {
		if name, exists := s.Attr("name"); exists {
			content, _ := s.Attr("content")
			metaTags = append(metaTags, MetaTag{Name: name, Content: content})
		}
	})
	return metaTags
}

// StopJavaScriptFetches prevents the current document from starting new
// window.fetch() requests.
//
// It also aborts fetch requests that were started through a wrapper previously
// installed by InstallFetchController.
//
// The change applies only to the current JavaScript browsing context. A page
// navigation or reload creates a new document and removes the controller.
func StopJavaScriptFetches(wd *vdi.WebDriver) error {
	if wd == nil {
		return nil
	}
	if *wd == nil {
		return nil
	}

	const script = `
return (() => {
	"use strict";

	const controllerKey = "__crowlerFetchController";

	// Install the controller if it was not installed earlier.
	if (!window[controllerKey]) {
		const originalFetch = window.fetch.bind(window);
		const activeControllers = new Set();

		const state = {
			stopped: false,
			originalFetch,
			activeControllers
		};

		window.fetch = function(input, init) {
			if (state.stopped) {
				return Promise.reject(
					new DOMException(
						"Fetch disabled by the CROWler",
						"AbortError"
					)
				);
			}

			const requestInit = init ? { ...init } : {};
			const internalController = new AbortController();
			const callerSignal = requestInit.signal;

			// Preserve cancellation requested by the original caller.
			if (callerSignal) {
				if (callerSignal.aborted) {
					internalController.abort(callerSignal.reason);
				} else {
					callerSignal.addEventListener(
						"abort",
						() => internalController.abort(callerSignal.reason),
						{ once: true }
					);
				}
			}

			requestInit.signal = internalController.signal;
			activeControllers.add(internalController);

			let result;
			try {
				result = originalFetch(input, requestInit);
			} catch (error) {
				activeControllers.delete(internalController);
				throw error;
			}

			return Promise.resolve(result).finally(() => {
				activeControllers.delete(internalController);
			});
		};

		window[controllerKey] = {
			stop() {
				state.stopped = true;

				for (const controller of activeControllers) {
					try {
						controller.abort("Fetch disabled by the CROWler");
					} catch (_) {
						// Continue aborting the remaining requests.
					}
				}

				activeControllers.clear();
			},

			start() {
				state.stopped = false;
			},

			isStopped() {
				return state.stopped;
			},

			activeCount() {
				return activeControllers.size;
			}
		};
	}

	window[controllerKey].stop();

	return {
		stopped: window[controllerKey].isStopped(),
		activeFetches: window[controllerKey].activeCount()
	};
})();
`

	if _, err := (*wd).ExecuteScript(script, nil); err != nil {
		return fmt.Errorf("stop JavaScript fetches: %w", err)
	}

	return nil
}
