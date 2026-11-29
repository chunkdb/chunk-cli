package chunkclient

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

func TestWatchUnwatchDrainsPushesAndAcknowledgement(t *testing.T) {
	socket, peer := net.Pipe()
	defer socket.Close()
	defer peer.Close()
	client := &Client{conn: socket, reader: bufio.NewReader(socket), writer: bufio.NewWriter(socket), timeout: time.Second}
	done := make(chan error, 1)
	go func() {
		r := bufio.NewReader(peer)
		line, err := r.ReadString('\n')
		if err != nil {
			done <- err
			return
		}
		if line != "WATCH world\r\n" {
			done <- fmt.Errorf("got %q", line)
			return
		}
		_, err = io.WriteString(peer, "%2\r\n$5\r\nepoch\r\n$32\r\n0123456789abcdef0123456789abcdef\r\n$8\r\nrevision\r\n:1\r\n")
		if err != nil {
			done <- err
			return
		}
		line, err = r.ReadString('\n')
		if err != nil || line != "UNWATCH\r\n" {
			done <- fmt.Errorf("got %q: %v", line, err)
			return
		}
		_, err = io.WriteString(peer, ">5\r\n$6\r\nresync\r\n$32\r\n0123456789abcdef0123456789abcdef\r\n:2\r\n_\r\n_\r\n+OK\r\n")
		done <- err
	}()
	if _, err := client.BeginWatch("WATCH world"); err != nil {
		t.Fatal(err)
	}
	if err := client.EndWatch(); err != nil {
		t.Fatal(err)
	}
	push, err := client.ReadWatch()
	if err != nil || push.Kind != KindPush || len(push.Items) != 5 {
		t.Fatalf("push %+v %v", push, err)
	}
	ack, err := client.ReadWatch()
	if err != nil || ack.Kind != KindSimple || ack.Text != "OK" {
		t.Fatalf("ack %+v %v", ack, err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestRawMemberWatchRebalance(t *testing.T) {
	const epoch = "0123456789abcdef0123456789abcdef"
	const assignment = "%5\r\n$5\r\nepoch\r\n$32\r\n" + epoch + "\r\n$8\r\nrevision\r\n:9\r\n" +
		"$10\r\ngeneration\r\n$5\r\ntoken\r\n$10\r\npartitions\r\n*2\r\n:0\r\n:1\r\n$6\r\nfuture\r\n%0\r\n"
	const rebalance = ">3\r\n$9\r\nrebalance\r\n$32\r\n" + epoch + "\r\n:9\r\n"
	client := newScriptedClient(t, assignment+">2\r\n$6\r\nfuture\r\n%0\r\n"+rebalance+"+PONG\r\n")
	reply, err := client.Do("WATCH world SLOT 'workers' MEMBER 'worker_a' ACK TIMEOUT 30000")
	if err != nil {
		t.Fatal(err)
	}
	gotEpoch, revision, err := WatchPositionMap(reply)
	generation, _ := reply.Lookup("generation")
	partitions, _ := reply.Lookup("partitions")
	if err != nil || gotEpoch != epoch || revision != 9 || generation.Kind != KindBulk || string(generation.Bulk) != "token" ||
		partitions.Kind != KindArray || len(partitions.Items) != 2 || partitions.Items[0].Text != "0" || partitions.Items[1].Text != "1" {
		t.Fatal(reply, err)
	}
	push, err := client.ReadWatch()
	if err != nil || push.Kind != KindPush || len(push.Items) != 3 || string(push.Items[0].Bulk) != "rebalance" ||
		string(push.Items[1].Bulk) != epoch || push.Items[2].Text != "9" {
		t.Fatal(push, err)
	}
	if pong, err := client.Do("PING"); err != nil || pong.Kind != KindSimple || pong.Text != "PONG" || client.Broken() != nil {
		t.Fatal(pong, err, client.Broken())
	}
}

func TestWatchRejectsNestedPush(t *testing.T) {
	if _, err := readReply(bufio.NewReader(strings.NewReader("*1\r\n>0\r\n"))); err == nil {
		t.Fatal("accepted nested push")
	}
}

func TestWatchReadConnectionLoss(t *testing.T) {
	socket, peer := net.Pipe()
	defer socket.Close()
	peer.Close()
	client := &Client{conn: socket, reader: bufio.NewReader(socket)}
	if _, err := client.ReadWatch(); err == nil {
		t.Fatal("connection loss succeeded")
	}
}
