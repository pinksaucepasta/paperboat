package containers

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/pinksaucepasta/paperboat/shared/installation"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

// File storage run by pbh is Garage (https://garagehq.deuxfleurs.fr/documentation/quick-start/): one node, S3 on
// loopback, reached from outside only through the proxy as files.<domain>.
const (
	storageImage  = "dxflrs/garage:v2.6.0@sha256:4b5a318fc9fe2fbec5d3af590eeafe05d83492e6411266fa0b9e215c20264013"
	storageS3     = "127.0.0.1:3900"
	storageRPC    = "127.0.0.1:3901"
	storageRegion = "garage"
	storageBucket = "paperboat"
	storageMemory = "1g"
)

// StorageKeys are what the server signs its requests with, made once by PrepareStorage.
type StorageKeys struct {
	AccessKey, SecretKey, Bucket string
	rpcSecret                    string
}

// StorageFolder holds the files and their index; it is what an owner copies to back the files up.
func StorageFolder(dir string) string { return filepath.Join(dir, "storage") }

// StorageContainer is the Docker container of the installation's file storage.
func StorageContainer(dir string) string { return serverContainer(installationOwner(dir), "storage") }

func storageKeysFile(dir string) string   { return filepath.Join(StorageFolder(dir), "keys.env") }
func storageConfigFile(dir string) string { return filepath.Join(StorageFolder(dir), "garage.toml") }

const storageConfig = `# Written by pbh.
metadata_dir = "/var/lib/garage/meta"
data_dir = "/var/lib/garage/data"
db_engine = "sqlite"
replication_factor = 1
rpc_bind_addr = "` + storageRPC + `"
rpc_public_addr = "` + storageRPC + `"

[s3_api]
s3_region = "` + storageRegion + `"
api_bind_addr = "` + storageS3 + `"
`

// PrepareStorage makes the folders, the configuration and, once, the keys.
func PrepareStorage(dir string) (StorageKeys, error) {
	if !filepath.IsAbs(dir) {
		return StorageKeys{}, errors.New("installation directory must be absolute")
	}
	for _, sub := range []string{"meta", "data"} {
		if err := os.MkdirAll(filepath.Join(StorageFolder(dir), sub), 0o700); err != nil {
			return StorageKeys{}, err
		}
	}
	keys, err := readStorageKeys(dir)
	if errors.Is(err, os.ErrNotExist) {
		var random [3][]byte
		for i, size := range []int{12, 32, 32} {
			random[i] = make([]byte, size)
			if _, err := rand.Read(random[i]); err != nil {
				return StorageKeys{}, err
			}
		}
		// Garage's own key format: GK and 24 hex digits, a secret of 64.
		keys = StorageKeys{AccessKey: "GK" + hex.EncodeToString(random[0]), SecretKey: hex.EncodeToString(random[1]),
			Bucket: storageBucket, rpcSecret: hex.EncodeToString(random[2])}
		err = WritePrivateFile(storageKeysFile(dir), []byte("GARAGE_DEFAULT_ACCESS_KEY="+keys.AccessKey+
			"\nGARAGE_DEFAULT_SECRET_KEY="+keys.SecretKey+"\nGARAGE_DEFAULT_BUCKET="+keys.Bucket+"\nGARAGE_RPC_SECRET="+keys.rpcSecret+"\n"))
	}
	if err != nil {
		return StorageKeys{}, fmt.Errorf("make the file storage's keys: %w", err)
	}
	if now, err := os.ReadFile(storageConfigFile(dir)); err != nil || !bytes.Equal(now, []byte(storageConfig)) {
		if err := WritePrivateFile(storageConfigFile(dir), []byte(storageConfig)); err != nil {
			return StorageKeys{}, fmt.Errorf("write the file storage's configuration: %w", err)
		}
	}
	return keys, nil
}

func readStorageKeys(dir string) (StorageKeys, error) {
	data, err := readPrivateFile(storageKeysFile(dir), 4<<10)
	if err != nil {
		return StorageKeys{}, err
	}
	values := map[string]string{}
	for _, line := range strings.Split(string(data), "\n") {
		if name, value, ok := strings.Cut(line, "="); ok {
			values[name] = value
		}
	}
	k := StorageKeys{AccessKey: values["GARAGE_DEFAULT_ACCESS_KEY"], SecretKey: values["GARAGE_DEFAULT_SECRET_KEY"],
		Bucket: values["GARAGE_DEFAULT_BUCKET"], rpcSecret: values["GARAGE_RPC_SECRET"]}
	if k.AccessKey == "" || k.SecretKey == "" || k.Bucket == "" || k.rpcSecret == "" {
		return StorageKeys{}, errors.New(storageKeysFile(dir) + " is damaged")
	}
	return k, nil
}

func storageArgs(dir, owner string, journald bool) []string {
	folder := StorageFolder(dir)
	args := []string{"run", "-d", "--name", serverContainer(owner, "storage"), "--label", ownerLabel + "=" + owner,
		"--network", "host", "--user", "0:0", "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
		"--read-only", "--tmpfs", "/tmp:rw,nosuid,nodev,size=64m", "--memory", storageMemory,
		"--stop-timeout", strconv.Itoa(serverStopSeconds), "--env-file", storageKeysFile(dir),
		"--mount", mountBind(storageConfigFile(dir), "/etc/garage.toml", true),
		"--mount", mountBind(filepath.Join(folder, "meta"), "/var/lib/garage/meta", false),
		"--mount", mountBind(filepath.Join(folder, "data"), "/var/lib/garage/data", false)}
	args = append(args, ContainerLogging(journald, "storage").dockerArgs()...)
	return append(args, storageImage, "/garage", "server", "--single-node", "--default-bucket")
}

// StartStorage runs Garage with what PrepareStorage made. A container that already runs with the same settings stays.
func StartStorage(ctx context.Context, dir string) error {
	keys, err := readStorageKeys(dir)
	if err != nil {
		return fmt.Errorf("read the file storage's keys: %w", err)
	}
	if err := EnsureImage(ctx, storageImage, nil); err != nil {
		return err
	}
	owner := installationOwner(dir)
	name := serverContainer(owner, "storage")
	args := storageArgs(dir, owner, journaldAvailable(ctx))
	secret, err := readPrivateFile(storageKeysFile(dir), 4<<10)
	if err != nil {
		return err
	}
	spec := argsSpec(append(append([]string(nil), args...), string(secret), storageConfig))
	info, exists, err := inspectContainer(ctx, name)
	if err != nil {
		return err
	}
	if !exists || !info.Running || info.Owner != owner || info.Spec != spec {
		if err := stopOwned(ctx, name, owner, serverStopSeconds); err != nil {
			return err
		}
		if _, err := docker(ctx, withLabel(args, specLabel+"="+spec)...); err != nil {
			return errors.New("start the file storage container failed")
		}
	}
	return limitStorage(ctx, dir, name, owner, keys.Bucket)
}

// keepStorage has the file storage run as long as the service does. Paperboat goes on without it: only files wait.
func (s *serverRuntime) keepStorage(ctx context.Context) {
	defer safego.Report()
	name, said := serverContainer(s.owner, "storage"), ""
	for started := false; ctx.Err() == nil; {
		running, err := containerRunning(ctx, name, s.owner)
		if err == nil && (!running || !started) {
			err = StartStorage(ctx, s.dir)
			started = err == nil
		}
		problem := ""
		if err != nil && ctx.Err() == nil {
			problem = err.Error()
			if exit := (*ChildExit)(nil); errors.As(err, &exit) && exit.LastLine != "" {
				problem += ": " + exit.LastLine
			}
		}
		if problem != "" && problem != said {
			fmt.Fprintf(s.out, "The file storage does not run and is started again: %s (pbh logs storage)\n", problem)
		}
		said = problem
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
		}
	}
}

// limitStorage gives the files at most half of their filesystem, so that they cannot fill the disk the database is on.
func limitStorage(ctx context.Context, dir, name, owner, bucket string) error {
	total, _, err := diskSpace(StorageFolder(dir))
	if err != nil {
		return fmt.Errorf("measure the file storage's disk: %w", err)
	}
	ready, cancel := context.WithTimeout(ctx, StartupTimeout)
	defer cancel()
	for {
		// The bucket appears a moment after the server starts.
		_, err := docker(ready, "exec", name, "/garage", "bucket", "set-quotas", "--max-size", strconv.FormatUint(total/2>>20, 10)+"MiB", bucket)
		if err == nil {
			return nil
		}
		if running, err := containerRunning(ready, name, owner); err == nil && !running {
			return &ChildExit{Err: errors.New("the file storage stopped while starting"), LastLine: lastOutputLine(name)}
		}
		select {
		case <-ready.Done():
			return &ChildExit{Err: errors.New("the file storage did not become ready"), LastLine: lastOutputLine(name)}
		case <-time.After(time.Second):
		}
	}
}

// StorageUse reads how much of its share the file storage uses, both in bytes.
func StorageUse(ctx context.Context, dir string) (used, share uint64, err error) {
	out, err := docker(ctx, "exec", StorageContainer(dir), "/garage", "json-api", "GetBucketInfo", `{"globalAlias":"`+storageBucket+`"}`)
	if err != nil {
		return 0, 0, errors.New("ask the file storage how full it is failed")
	}
	var info struct {
		Bytes  uint64 `json:"bytes"`
		Quotas struct {
			MaxSize uint64 `json:"maxSize"`
		} `json:"quotas"`
	}
	if err := json.Unmarshal(out, &info); err != nil {
		return 0, 0, fmt.Errorf("read how full the file storage is: %w", err)
	}
	if info.Quotas.MaxSize == 0 {
		return 0, 0, errors.New("the file storage has no share of the disk set yet")
	}
	// A share that became smaller than what is stored is full.
	return min(info.Bytes, info.Quotas.MaxSize), info.Quotas.MaxSize, nil
}

// ServerSettings are the settings that make the server use this storage; filesHost is its public name, which browsers
// and computers fetch files from.
func (k StorageKeys) ServerSettings(filesHost string) map[string]string {
	m := objectSettings("https://"+filesHost, storageRegion, k.Bucket, "true", k.AccessKey, k.SecretKey)
	m["PAPERBOAT_DIAGNOSTICS_OBJECT_INTERNAL_ADDRESS"] = storageS3
	return m
}

func objectSettings(endpoint, region, bucket, pathStyle, access, secret string) map[string]string {
	const prefix = "PAPERBOAT_DIAGNOSTICS_OBJECT_"
	return map[string]string{prefix + "ENDPOINT": endpoint, prefix + "REGION": region, prefix + "BUCKET": bucket,
		"PAPERBOAT_DIAGNOSTICS_FORCE_PATH_STYLE": pathStyle, "PAPERBOAT_DIAGNOSTICS_ACCESS_KEY": access, "PAPERBOAT_DIAGNOSTICS_SECRET_KEY": secret}
}

var ownStorageFields = []string{"ENDPOINT", "REGION", "BUCKET", "PATH_STYLE", "ACCESS_KEY", "SECRET_KEY"}

// KnownStorageSetting reports whether name is a setting OwnStorage reads, so that a typo is refused.
func KnownStorageSetting(name string) bool {
	field, ok := strings.CutPrefix(name, installation.StorageToS3Prefix)
	for _, known := range ownStorageFields {
		if ok && field == known {
			return true
		}
	}
	return false
}

// OwnStorage turns the settings of the person's own S3 into the server's, nil when none is set. get answers a setting's
// value, "" when it is not set, with NAME_FILE resolved.
func OwnStorage(get func(name string) (string, error)) (map[string]string, error) {
	v, set := map[string]string{}, false
	for _, field := range ownStorageFields {
		value, err := get(installation.StorageToS3Prefix + field)
		if err != nil {
			return nil, err
		}
		if strings.ContainsFunc(value, unicode.IsControl) || value != strings.TrimSpace(value) || len(value) > 4<<10 {
			return nil, fmt.Errorf("%s%s has a line break or control character, is too long or starts or ends with a space", installation.StorageToS3Prefix, field)
		}
		v[field], set = value, set || value != ""
	}
	if !set {
		return nil, nil
	}
	if v["PATH_STYLE"] == "" {
		v["PATH_STYLE"] = "false"
	}
	for _, field := range ownStorageFields {
		if v[field] == "" {
			return nil, fmt.Errorf("%s%s is missing", installation.StorageToS3Prefix, field)
		}
	}
	bad := func(field, need string) (map[string]string, error) {
		return nil, fmt.Errorf("%s%s %s", installation.StorageToS3Prefix, field, need)
	}
	endpoint := strings.TrimSuffix(v["ENDPOINT"], "/")
	if !strings.Contains(endpoint, "://") {
		endpoint = "https://" + endpoint
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" ||
		(!ValidDomain(strings.ToLower(u.Hostname())) && net.ParseIP(u.Hostname()) == nil) {
		return bad("ENDPOINT", "must be the https address of the S3 service, without a path")
	}
	// The limits of the server's own configuration check.
	switch {
	case len(v["REGION"]) > 128 || strings.ContainsAny(v["REGION"], "/ "):
		return bad("REGION", "is not a region name")
	case len(v["BUCKET"]) < 3 || len(v["BUCKET"]) > 63 || strings.ContainsAny(v["BUCKET"], "/ "):
		return bad("BUCKET", "is not a bucket name")
	case v["PATH_STYLE"] != "true" && v["PATH_STYLE"] != "false":
		return bad("PATH_STYLE", "must be true or false")
	case len(v["ACCESS_KEY"]) < 3:
		return bad("ACCESS_KEY", "is too short")
	case len(v["SECRET_KEY"]) < 8:
		return bad("SECRET_KEY", "is too short")
	}
	return objectSettings(endpoint, v["REGION"], v["BUCKET"], v["PATH_STYLE"], v["ACCESS_KEY"], v["SECRET_KEY"]), nil
}
