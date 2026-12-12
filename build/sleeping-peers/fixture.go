// Create two disposable, paired registrations and publish only on the sender.
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/UberDever/muh-disk/internal/replica"
)

func check(err error) {
	if err != nil {
		panic(err)
	}
}

func main() {
	if len(os.Args) != 5 {
		panic("usage: fixture <output-directory> <sender-IP> <receiver-IP> <slot-unix>")
	}
	dir := os.Args[1]
	unix, err := strconv.ParseInt(os.Args[4], 10, 64)
	check(err)
	due := time.Unix(unix, 0).UTC()
	schedule := replica.SyncSchedule{StartMinuteUTC: due.Hour()*60 + due.Minute(), EveryHours: 1, ListenMinutes: 15}
	var devices []*replica.Device
	for _, role := range []string{"sender", "receiver"} {
		device, err := replica.OpenDevice(filepath.Join(dir, role, "repositories"), new(replica.Journal), false)
		check(err)
		defer device.Close()
		devices = append(devices, device)
	}
	senderDevice, receiverDevice := devices[0], devices[1]
	rules := replica.DefaultMIMERules
	sender, err := senderDevice.OpenFolder(filepath.Join(dir, "sender", "repositories", "sender"), filepath.Join(dir, "sender", "folders", "sender"), false, &rules)
	check(err)
	senderInvite, _ := senderDevice.Invitation()
	receiverInvite, _ := receiverDevice.Invitation()
	check(senderDevice.Pair("receiver", receiverInvite))
	check(receiverDevice.Pair("sender", senderInvite))
	check(sender.Share(senderDevice.Peers()[0].ID, true))
	offers, err := receiverDevice.Offers(context.Background(), sender.ID)
	check(err)
	receiver, err := receiverDevice.Accept(filepath.Join(dir, "receiver", "repositories", "receiver"), filepath.Join(dir, "receiver", "folders", "receiver"), sender.ID, offers[0])
	check(err)
	repos := []*replica.Repo{sender, receiver}
	for i, r := range repos {
		peer := repos[1-i]
		address := net.JoinHostPort(os.Args[3-i], strconv.Itoa(peer.Config().Port))
		check(devices[i].Pair(peer.Config().Name, address+"#"+peer.ID))
		check(r.ConfigureSyncSchedule(schedule))
	}
	note := []byte("Published while both replicas are awake.\n")
	blob := bytes.Repeat([]byte{0x73, 0x6c, 0x6f, 0x74, 0xff}, 300000)
	check(os.WriteFile(filepath.Join(sender.Folder, "note.txt"), note, 0600))
	check(os.WriteFile(filepath.Join(sender.Folder, "photo.jpg"), blob, 0600))
	check(sender.SelectAll())
	check(sender.SubmitSelection())
	check(sender.CommitSync(nil))
	head, complete := sender.Heads()
	for limit := time.Now().Add(15 * time.Second); head == "" || complete != head; head, complete = sender.Heads() {
		if time.Now().After(limit) {
			panic("sender checkout did not complete")
		}
		time.Sleep(50 * time.Millisecond)
	}
	for _, r := range repos {
		r.Close()
		path := filepath.Join(r.Root, "repo.json")
		b, err := os.ReadFile(path)
		check(err)
		var settings map[string]json.RawMessage
		check(json.Unmarshal(b, &settings))
		settings["Folder"], err = json.Marshal("/storage/emulated/0/" + filepath.Base(r.Folder))
		check(err)
		b, err = json.Marshal(settings)
		check(err)
		check(os.WriteFile(path, b, 0600))
	}
	check(json.NewEncoder(os.Stdout).Encode(map[string]string{
		"head": head, "note": fmt.Sprintf("%x", sha256.Sum256(note)), "blob": fmt.Sprintf("%x", sha256.Sum256(blob)),
	}))
}
