package service

import (
	"testing"

	"github.com/kukumi1/fluxlite/internal/model"
)

// 页面还没取走的读数被同一台机器的新读数替换；发布永不阻塞，哪怕页面一直不取。
func TestLiveEventsKeepTheNewestReadingPerNode(t *testing.T) {
	svc := &Service{events: newLiveEvents()}
	sub := svc.SubscribeEvents()
	defer sub.Close()

	reading := func(node int64, cpu float64) *model.NodeMetrics {
		return &model.NodeMetrics{NodeID: node, CPUPercent: &cpu}
	}
	for i := range 1000 {
		svc.events.publishMetrics(reading(1, float64(i)))
	}
	svc.events.publishMetrics(reading(2, 5))
	svc.events.publishAudit()

	select {
	case <-sub.Ready():
	default:
		t.Fatal("有变化时应发出提醒")
	}
	batch := sub.Take()
	if len(batch.Metrics) != 2 || *batch.Metrics[1].CPUPercent != 999 || !batch.Audit {
		t.Fatalf("应只留每台机器的最新读数: %+v", batch)
	}
	if again := sub.Take(); len(again.Metrics) != 0 || again.Audit {
		t.Fatalf("取走后应清空: %+v", again)
	}

	sub.Close()
	svc.events.publishAudit()
	if late := sub.Take(); late.Audit {
		t.Fatal("关闭后的订阅不该再收到变化")
	}
}
