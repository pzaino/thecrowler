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

// Package main (addSite) is a command line that allows to add sources to
// crawl to TheCROWler DB.
package main

import (
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"strconv"
	"strings"

	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
	cdb "github.com/pzaino/thecrowler/v2/pkg/database"

	_ "github.com/lib/pq"
)

var (
	config      cfg.Config
	forceInsert bool
)

func insertWebsite(db *sql.DB, source *cdb.Source) error {
	// SQL statement to insert a new website
	stmt := `INSERT INTO Sources (
				source_uid,
				url,
				last_crawled_at,
				status,
				category_id,
				usr_id,
				restricted,
				flags,
				config
			) VALUES (
				$1,
				$2,
				NULL,
				'pending',
				$3,
				$4,
				$5,
				$6,
				$7
			) RETURNING source_id;
		`

	// Normalize the URL
	source.URL = normalizeURL(source.URL)

	// Execute the SQL statement and get the ID of the inserted website.
	var id uint64
	if err := db.QueryRow(
		stmt,
		cdb.CalculateSourceUID(source.Name, source.URL),
		source.URL,
		source.CategoryID,
		source.UsrID,
		source.Restricted,
		source.Flags,
		source.Config,
	).Scan(&id); err != nil {
		return err
	}

	fmt.Println("Website inserted successfully! Assigned Source ID: ", id)
	return nil
}

// normalizeURL normalizes a URL by trimming trailing slashes and converting it to lowercase.
func normalizeURL(url string) string {
	// Trim spaces
	url = strings.TrimSpace(url)
	// Trim trailing slash
	url = strings.TrimRight(url, "/")

	url = prepareURL(url)

	return url
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		log.Fatal(err)
	}
}

func run(args []string) error {
	flagsSet := flag.NewFlagSet("addSource", flag.ContinueOnError)
	configFile := flagsSet.String("config", "config.yaml", "Path to the configuration file")
	url := flagsSet.String("url", "", "URL of the website to add")
	bulk := flagsSet.String("bulk", "", "Add multiple websites from a CSV file")
	catID := flagsSet.Uint64("catID", 0, "Category ID")
	usrID := flagsSet.Uint64("usrID", 0, "User ID")
	restricted := flagsSet.Uint("restricted", 1, "Restricted crawling")
	sourceFlags := flagsSet.Uint("flags", 0, "Flags")
	sourceConfig := flagsSet.String("srccfg", "", "Source configuration file")
	force := flagsSet.Bool("force", false, "Force the insertion of the website even if the config file is not found or it is invalid")
	if err := flagsSet.Parse(args); err != nil {
		return err
	}

	forceInsert = *force

	// Read the configuration file
	var err error
	config, err = cfg.LoadConfig(*configFile)
	if err != nil {
		return err
	}

	// Check if the URL is provided
	if *url == "" && *bulk == "" {
		return errors.New("please provide a URL of the website to add or a file name for a bulk add")
	}

	// Database connection setup (replace with your actual database configuration)
	psqlInfo := fmt.Sprintf("host=%s port=%d user=%s password=%s dbname=%s sslmode=disable",
		config.Database.Host, config.Database.Port,
		config.Database.User, config.Database.Password, config.Database.DBName)
	db, err := sql.Open(cdb.DBPostgresStr, psqlInfo)
	if err != nil {
		return err
	}
	defer db.Close() //nolint:errcheck // We can't check the error in a defer statement

	// Check if the URL is provided
	if *url != "" {
		// Generate the Source
		source := cdb.Source{
			URL:        *url,
			CategoryID: *catID,
			UsrID:      *usrID,
			Restricted: *restricted,
			Flags:      *sourceFlags,
			Status:     0,
		}
		// Check if the source configuration file is provided
		if *sourceConfig != "" {
			source.Config, err = getSourceConfig(*sourceConfig)
			if err != nil {
				return fmt.Errorf("error reading source configuration file: %w", err)
			}
		}

		// Insert the website
		if err := insertWebsite(db, &source); err != nil {
			return fmt.Errorf("error inserting website: %w", err)
		}
	}

	// Check if the bulk file is provided
	if *bulk != "" {
		// Read the file and insert the websites
		if err := insertWebsitesFromFile(db, *bulk); err != nil {
			return fmt.Errorf("error inserting websites from file: %w", err)
		}
	}

	return nil
}

// insertWebsitesFromFile inserts websites from a CSV file into the database.
// CSV format: URL, Category ID, UsrID, Restricted, Flags, ConfigFileName
func insertWebsitesFromFile(db *sql.DB, filename string) error {
	// Read the csv file
	file, err := os.Open(filename) //nolint:gosec // We are not using the file for sensitive data
	if err != nil {
		return err
	}
	defer file.Close() //nolint:errcheck // We can't check the error in a defer statement

	// Create a new CSV reader
	r := csv.NewReader(file)
	r.FieldsPerRecord = -1

	// Read the CSV records
	for {
		// Read the record from the CSV file
		record, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			if !forceInsert {
				return err
			}
		}

		// Check if record is empty
		if len(record) == 0 {
			continue
		}

		// Create a new SourceRecord
		var categoryID uint64
		if len(record) > 1 {
			categoryID, err = strconv.ParseUint(strings.TrimSpace(record[1]), 10, 64)
			if err != nil {
				return err
			}
		}

		var usrID uint64
		if len(record) > 2 {
			usrID, err = strconv.ParseUint(strings.TrimSpace(record[2]), 10, 64)
			if err != nil {
				return err
			}
		}

		restricted := uint(1)
		if len(record) > 3 {
			restricted64, err := strconv.ParseUint(strings.TrimSpace(record[3]), 10, 32)
			if err != nil {
				return err
			}
			restricted = uint(restricted64)
		}

		flags := uint(0)
		if len(record) > 4 {
			flags64, err := strconv.ParseUint(strings.TrimSpace(record[4]), 10, 32)
			if err != nil {
				return err
			}
			flags = uint(flags64)
		}

		sourceRecord := cdb.Source{
			URL:        prepareURL(record[0]),
			CategoryID: categoryID,
			UsrID:      usrID,
			Restricted: restricted,
			Flags:      flags,
			Status:     0,
		}

		// Check if the row has a config file name
		if len(record) > 5 {
			sourceRecord.Config, err = getSourceConfig(strings.TrimSpace(record[5]))
			if err != nil {
				if forceInsert {
					fmt.Printf("Error reading source configuration file for %s: %v\n", sourceRecord.URL, err)
					sourceRecord.Config = nil
				} else {
					return err
				}
			}
		}

		// Insert the website
		if err := insertWebsite(db, &sourceRecord); err != nil {
			if forceInsert {
				fmt.Printf("Error inserting website %s: %v\n", sourceRecord.URL, err)
				continue
			}
			return err
		}
	}

	return nil
}

func prepareURL(url string) string {
	// Trim spaces
	url = strings.TrimSpace(url)
	// Trim trailing slash
	url = strings.TrimRight(url, "/")

	// Replace squatted characters in the URL
	url = strings.Replace(url, "[.]", ".", -1)
	url = strings.Replace(url, "(.)", ".", -1)
	url = strings.Replace(url, "{.}", ".", -1)
	url = strings.Replace(url, "[:]", ":", -1)
	url = strings.Replace(url, "(:)", ":", -1)
	url = strings.Replace(url, "{:}", ":", -1)
	url = strings.Replace(url, "[/]", "/", -1)
	url = strings.Replace(url, "(/)", "/", -1)
	url = strings.Replace(url, "{/}", "/", -1)
	url = strings.Replace(url, "[?]", "?", -1)
	url = strings.Replace(url, "(?)", "?", -1)
	url = strings.Replace(url, "{?}", "?", -1)

	// Restore defanged schemes after replacing obfuscated punctuation.
	if strings.HasPrefix(url, "hxxp://") {
		url = strings.Replace(url, "hxxp://", "http://", 1)
	}
	if strings.HasPrefix(url, "hxxps://") {
		url = strings.Replace(url, "hxxps://", "https://", 1)
	}
	if strings.HasPrefix(url, "fxp://") {
		url = strings.Replace(url, "fxp://", "ftp://", 1)
	}
	if strings.HasPrefix(url, "fxps://") {
		url = strings.Replace(url, "fxps://", "ftps://", 1)
	}

	return url
}

func getSourceConfig(configFile string) (*json.RawMessage, error) {
	sourceConfig := cfg.SourceConfig{}
	sourceConfigRaw := json.RawMessage{}
	if strings.TrimSpace(configFile) != "" {
		// Read the config file
		configFile, err := os.ReadFile(configFile) //nolint:gosec // We are not using the file for sensitive data
		if err != nil {
			return &sourceConfigRaw, err
		}

		// Unmarshal the config file
		if err := json.Unmarshal(configFile, &sourceConfig); err != nil {
			return &sourceConfigRaw, err
		}
		if err := config.ValidateSourceVDIIdentityOverrides(sourceConfig); err != nil {
			return &sourceConfigRaw, fmt.Errorf("validating source VDI identity: %w", err)
		}

		// Cast the config to a JSON.RawMessage
		sourceConfigRaw = json.RawMessage(configFile)

	}
	return &sourceConfigRaw, nil
}
