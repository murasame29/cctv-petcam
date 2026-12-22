package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	core "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	"sigs.k8s.io/controller-runtime/pkg/manager"
)

var cameraKind = schema.GroupVersionKind{Group: "petcam.murasame29.io", Version: "v1alpha1", Kind: "Camera"}

type controller struct {
	client.Client
	namespace, root string
	workers         map[string]*worker
	reserve         uint64
	backup          bool
}

func main() {
	if len(os.Args) > 1 {
		if len(os.Args) == 2 && os.Args[1] == "compact" {
			if err := runCompactor(ctrl.SetupSignalHandler()); err != nil {
				log.Fatal(err)
			}
			return
		}
		if len(os.Args) == 2 && os.Args[1] == "local" {
			if err := local(ctrl.SetupSignalHandler()); err != nil {
				log.Fatal(err)
			}
			return
		}
		if len(os.Args) != 2 || os.Args[1] != "index" {
			log.Fatal("usage: rec [index|local|compact]")
		}
		if err := indexRecordings(ctrl.SetupSignalHandler(), os.Getenv("DATABASE_URL"), os.Getenv("NATS_URL")); err != nil {
			log.Fatal(err)
		}
		return
	}
	ctrl.SetLogger(zap.New())
	namespace := os.Getenv("POD_NAMESPACE")
	root := os.Getenv("RECORDING_DIR")
	if namespace == "" || !filepath.IsAbs(root) || os.Getenv("NATS_URL") == "" {
		log.Fatal("set POD_NAMESPACE, absolute RECORDING_DIR and NATS_URL")
	}
	backup := os.Getenv("RECORDER_ROLE") == "backup"
	lease := "rec.petcam.murasame29.io"
	if backup {
		lease = "backup." + lease
	}
	cfg := ctrl.GetConfigOrDie()
	mgr, err := ctrl.NewManager(cfg, ctrl.Options{LeaderElection: true, LeaderElectionNamespace: namespace, LeaderElectionID: lease})
	if err != nil {
		log.Fatal(err)
	}
	api, err := client.New(cfg, client.Options{})
	if err != nil {
		log.Fatal(err)
	}
	reserve, err := strconv.ParseUint(os.Getenv("RESERVE_MIB"), 10, 40)
	if err != nil && os.Getenv("RESERVE_MIB") != "" {
		log.Fatal("invalid RESERVE_MIB")
	}
	c := &controller{backup: backup, Client: api, namespace: namespace, root: root, workers: make(map[string]*worker), reserve: reserve << 20}
	if err = mgr.Add(manager.RunnableFunc(c.run)); err != nil {
		log.Fatal(err)
	}
	if err = mgr.Start(ctrl.SetupSignalHandler()); err != nil {
		log.Fatal(err)
	}
}

func (c *controller) run(ctx context.Context) error {
	if err := os.MkdirAll(c.root, 0750); err != nil {
		return err
	}
	publisherCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); publish(publisherCtx, c.root, os.Getenv("NATS_URL")) }()
	defer func() { cancel(); <-done }()
	defer func() {
		for _, w := range c.workers {
			w.stop()
		}
	}()
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		if err := c.sync(ctx); err != nil {
			log.Printf("camera sync: %v", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

func (c *controller) storageReady() bool {
	if c.reserve == 0 {
		return true
	}
	var stat syscall.Statfs_t
	return syscall.Statfs(c.root, &stat) == nil && stat.Bavail*uint64(stat.Bsize) > c.reserve
}

func (c *controller) sync(ctx context.Context) error {
	ready := c.storageReady()
	if !ready {
		for uid, w := range c.workers {
			w.stop()
			delete(c.workers, uid)
		}
	}
	list := &unstructured.UnstructuredList{}
	list.SetGroupVersionKind(cameraKind.GroupVersion().WithKind("CameraList"))
	if err := c.List(ctx, list, client.InNamespace(c.namespace)); err != nil {
		return err
	}
	sort.Slice(list.Items, func(i, j int) bool { return list.Items[i].GetName() < list.Items[j].GetName() })
	active := map[string]bool{}
	for i := range list.Items {
		cam := &list.Items[i]
		enabled, set, _ := unstructured.NestedBool(cam.Object, "spec", "recording", "enabled")
		replicas, _, _ := unstructured.NestedInt64(cam.Object, "spec", "recording", "replicas")
		if (!set || enabled) && (!c.backup || replicas == 2) {
			active[string(cam.GetUID())] = true
		}
	}
	for uid, w := range c.workers {
		if !active[uid] {
			w.stop()
			delete(c.workers, uid)
		}
	}
	for i := range list.Items {
		cam := &list.Items[i]
		uid := string(cam.GetUID())
		phase := "Disabled"
		if active[uid] && !ready {
			phase = "StorageUnavailable"
		} else if active[uid] {
			phase = c.reconcile(ctx, cam, uid)
		}
		// Merge only this recorder's fields. The two leaders reconcile independently.
		previous := cam.DeepCopy()
		status, _, _ := unstructured.NestedMap(cam.Object, "status")
		if status == nil {
			status = map[string]any{}
		}
		phaseKey, lastKey, generationKey := "phase", "lastSegment", "observedGeneration"
		if c.backup {
			phaseKey, lastKey, generationKey = "backupPhase", "backupLastSegment", "backupObservedGeneration"
		}
		status[phaseKey] = phase
		status[generationKey] = cam.GetGeneration()
		delete(status, lastKey)
		if w := c.workers[uid]; w != nil && !w.last.IsZero() {
			status[lastKey] = w.last.UTC().Format(time.RFC3339)
		}
		if reflect.DeepEqual(cam.Object["status"], status) {
			continue
		}
		cam.Object["status"] = status
		if err := c.Status().Patch(ctx, cam, client.MergeFrom(previous)); err != nil {
			log.Printf("status %s: %v", cam.GetName(), err)
		}
	}
	return nil
}

func (c *controller) reconcile(ctx context.Context, cam *unstructured.Unstructured, uid string) string {
	w := c.workers[uid]
	if w == nil && len(c.workers) >= 10 {
		return "CapacityExceeded"
	}
	src, err := c.source(ctx, cam)
	if err != nil {
		if !errors.Is(err, errSource) {
			return "CredentialsUnavailable"
		}
		if w != nil {
			w.stop()
			delete(c.workers, uid)
		}
		return "InvalidSource"
	}
	if w == nil || w.source != src {
		if w != nil {
			w.stop()
		}
		w = &worker{backup: c.backup, source: src, dir: filepath.Join(c.root, uid)}
		c.workers[uid] = w
	}
	return w.tick(ctx)
}

type source struct{ address, transport string }

var errSource = errors.New("invalid camera source")

func (c *controller) source(ctx context.Context, cam *unstructured.Unstructured) (source, error) {
	data, _, _ := unstructured.NestedMap(cam.Object, "spec", "source")
	raw, _, _ := unstructured.NestedString(data, "url")
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "rtsp" || u.Hostname() == "" || u.User != nil {
		return source{}, errSource
	}
	name, ok, _ := unstructured.NestedString(data, "credentialsSecretRef", "name")
	if ok {
		if !strings.HasPrefix(name, "camera-") {
			return source{}, errSource
		}
		var secret core.Secret
		if err := c.Get(ctx, client.ObjectKey{Namespace: c.namespace, Name: name}, &secret); err != nil {
			if apierrors.IsNotFound(err) {
				return source{}, errSource
			}
			return source{}, fmt.Errorf("credentials: %w", err)
		}
		if len(secret.Data["username"]) == 0 || len(secret.Data["password"]) == 0 {
			return source{}, errSource
		}
		u.User = url.UserPassword(string(secret.Data["username"]), string(secret.Data["password"]))
	}
	transport, _, _ := unstructured.NestedString(data, "transport")
	if transport == "" {
		transport = "tcp"
	}
	return source{u.String(), transport}, nil
}
