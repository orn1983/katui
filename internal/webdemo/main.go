// Command webdemo runs a disposable, loopback-only Kafka broker for Katui demos.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kfake"
	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/protobuf/encoding/protowire"
)

const (
	ordersTopic    = "demo.orders"
	warehouseTopic = "demo.warehouse.csv"
	shipmentsTopic = "demo.shipments.protobuf"
)

func main() {
	port := flag.Int("port", 19092, "loopback port for the disposable Kafka broker")
	flag.Parse()
	if err := run(*port); err != nil {
		log.Fatal(err)
	}
}

func run(port int) error {
	broker, err := kfake.NewCluster(
		kfake.Ports(port),
		kfake.ListenFn(func(network, address string) (net.Listener, error) {
			_, port, err := net.SplitHostPort(address)
			if err != nil {
				return nil, err
			}
			return net.Listen(network, net.JoinHostPort("127.0.0.1", port))
		}),
		kfake.SeedTopics(2, ordersTopic),
		kfake.SeedTopics(1, warehouseTopic, shipmentsTopic),
	)
	if err != nil {
		return err
	}
	defer broker.Close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := seed(ctx, broker.ListenAddrs()); err != nil {
		return err
	}
	fmt.Printf("Kafka demo ready. Run ./bin/katui-web -b %s --enable-native-tui\n", broker.ListenAddrs()[0])
	<-ctx.Done()
	return nil
}

func seed(ctx context.Context, brokers []string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	client, err := kgo.NewClient(kgo.SeedBrokers(brokers...), kgo.RecordPartitioner(kgo.ManualPartitioner()))
	if err != nil {
		return err
	}
	defer client.Close()

	now := time.Now()
	var records []*kgo.Record
	for index := range 12 {
		id := fmt.Sprintf("ORD-%04d", index+1001)
		items := []map[string]any{{"sku": "cable-usb-c", "quantity": 1 + index%4}, {"sku": "desk-stand", "quantity": 1}}
		order, err := json.Marshal(map[string]any{
			"order_id": id, "status": []string{"received", "packed", "shipped"}[index%3],
			"destination": map[string]any{"city": "Reykjavík", "country": "IS"}, "items": items,
		})
		if err != nil {
			return err
		}
		at := now.Add(time.Duration(index-12) * time.Minute)
		records = append(records, &kgo.Record{
			Topic: ordersTopic, Partition: int32(index % 2), Key: []byte(id), Value: order, Timestamp: at,
			Headers: []kgo.RecordHeader{{Key: "content-type", Value: []byte("application/json")}},
		})
		records = append(records, &kgo.Record{
			Topic: shipmentsTopic, Key: []byte(id), Value: shipment(id, index), Timestamp: at,
			Headers: []kgo.RecordHeader{{Key: "message-type", Value: []byte("katui.demo.Shipment")}},
		})
	}
	for index, depot := range []string{"Harbor", "Airport", "City"} {
		csv := "depot,sku,on_hand,reserved\n" +
			fmt.Sprintf("%s,cable-usb-c,%d,%d\n%s,desk-stand,%d,%d\n", depot, 42+index, 3+index, depot, 16+index, index)
		records = append(records, &kgo.Record{Topic: warehouseTopic, Key: []byte(depot), Value: []byte(csv), Timestamp: now})
	}
	if err := client.ProduceSync(ctx, records...).FirstErr(); err != nil {
		return err
	}
	admin := kadm.NewClient(client)
	var fulfillment, analytics kadm.Offsets
	fulfillment.AddOffset(ordersTopic, 0, 4, -1)
	fulfillment.AddOffset(ordersTopic, 1, 2, -1)
	fulfillment.AddOffset(shipmentsTopic, 0, 8, -1)
	analytics.AddOffset(shipmentsTopic, 0, 12, -1)
	analytics.AddOffset(warehouseTopic, 0, 3, -1)
	if err := admin.CommitAllOffsets(ctx, "demo-fulfillment", fulfillment); err != nil {
		return err
	}
	return admin.CommitAllOffsets(ctx, "demo-analytics", analytics)
}

func stringField(message []byte, field protowire.Number, value string) []byte {
	return protowire.AppendString(protowire.AppendTag(message, field, protowire.BytesType), value)
}

func shipment(id string, index int) []byte {
	message := stringField(nil, 1, id)
	message = stringField(message, 2, []string{"packed", "in_transit", "delivered"}[index%3])
	message = protowire.AppendVarint(protowire.AppendTag(message, 3, protowire.VarintType), uint64(index%4+1))
	location := stringField(nil, 1, "IS")
	location = stringField(location, 2, "Reykjavík")
	message = protowire.AppendBytes(protowire.AppendTag(message, 4, protowire.BytesType), location)
	return stringField(message, 5, "scan-"+strconv.Itoa(100+index))
}
