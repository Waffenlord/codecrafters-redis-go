package config

import (
	"context"
	"errors"
	"flag"
	"log"
	"net"
	"strconv"
	"strings"
	"sync"
)

var port = flag.Int("port", 6379, "port to listen on")
var replicaOf = flag.String("replicaof", "", "host port of the master to replicate from")

type Role string

const (
	MasterRole Role = "master"
	SlaveRole  Role = "slave"
)

type Replica struct {
	Conn      net.Conn
	AckOffset int64
}

type Config struct {
	Port             int
	Role             Role
	MasterReplId     string
	MasterReplOffset int64
	ReplicaOfHost    string
	ReplicaOfPort    int
	Replicas         map[net.Conn]*Replica
	Mu               sync.RWMutex
	AckChanged       chan struct{}
}

func NewConfig() *Config {
	role := MasterRole
	replicaValue := *replicaOf
	replicaOfHost := ""
	replicaOfPort := 0
	if replicaValue != "" {
		host, port, err := parseReplicaOf(replicaValue)
		if err != nil {
			log.Fatal(err.Error())
		}
		role = SlaveRole
		replicaOfHost = host
		replicaOfPort = port
	}
	return &Config{
		Port:             *port,
		Role:             role,
		MasterReplId:     "75cd7bc10c49047e0d163660f3b90625b1af31dc",
		MasterReplOffset: 0,
		ReplicaOfHost:    replicaOfHost,
		ReplicaOfPort:    replicaOfPort,
		Replicas:         make(map[net.Conn]*Replica),
		AckChanged:       make(chan struct{}),
	}
}

func parseReplicaOf(replicaValue string) (string, int, error) {
	parts := strings.Split(replicaValue, " ")
	if len(parts) != 2 {
		return "", 0, errors.New("invalid parameters for replica of")
	}
	port, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil {
		return "", 0, err
	}
	return parts[0], int(port), nil
}

func (sc *Config) RegisterReplica(c net.Conn) {
	sc.Mu.Lock()
	defer sc.Mu.Unlock()
	sc.Replicas[c] = &Replica{
		Conn: c,
	}
}

func (sc *Config) PropagateCommand(c string, isAckRequest bool) {
	sc.Mu.Lock()
	defer sc.Mu.Unlock()
	encoded := []byte(c)
	if !isAckRequest && sc.Role == MasterRole {
		sc.MasterReplOffset += int64(len(encoded))
	}

	for conn := range sc.Replicas {
		if _, err := conn.Write(encoded); err != nil {
			delete(sc.Replicas, conn)
			continue
		}
	}
}

func (sc *Config) IncrementOffset(count int64) {
	sc.Mu.Lock()
	defer sc.Mu.Unlock()

	sc.MasterReplOffset += count
}

func (sc *Config) GetOffset() int64 {
	sc.Mu.RLock()
	defer sc.Mu.RUnlock()

	return sc.MasterReplOffset
}

func (sc *Config) GetNumberOfReplicas() int {
	sc.Mu.RLock()
	defer sc.Mu.RUnlock()

	return len(sc.Replicas)
}

func (sc *Config) UpdateReplicaOffset(clientConn net.Conn, offset int) error {
	sc.Mu.Lock()
	defer sc.Mu.Unlock()

	replica, ok := sc.Replicas[clientConn]
	if !ok {
		return errors.New("couldn't find the replica connection")
	}
	if offset > int(replica.AckOffset) {
		replica.AckOffset = int64(offset)

		close(sc.AckChanged)
		sc.AckChanged = make(chan struct{})
	}

	return nil
}

func (sc *Config) CountReplicasAcks() int {
	sc.Mu.RLock()
	defer sc.Mu.RUnlock()

	count := 0
	for _, replica := range sc.Replicas {
		if replica.AckOffset >= sc.MasterReplOffset {
			count++
		}
	}

	return count
}

func (sc *Config) WaitForReplicas(ctx context.Context, required int) int {
	for {
		count := sc.CountReplicasAcks()

		changed := sc.AckChanged

		if count >= required {
			return count
		}

		select {
		case <-changed:
		case <-ctx.Done():
			return sc.CountReplicasAcks()
		}
	}
}