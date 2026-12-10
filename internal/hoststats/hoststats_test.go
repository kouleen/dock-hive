package hoststats

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/kouleen/dock-hive/internal/model"
)

// 仿真 Ubuntu 主机脚本输出：两段 /proc/stat、完整 /proc/meminfo、df 根分区。
const fixtureOK = `===DOCKHIVE_PROCSTAT===
cpu  1000 200 300 8000 100 0 50 0 0 0
cpu  1100 200 350 8100 100 0 50 0 0 0
===DOCKHIVE_MEMINFO===
MemTotal:        8048124 kB
MemFree:         1200000 kB
MemAvailable:    4000000 kB
Buffers:          200000 kB
Cached:          2100000 kB
===DOCKHIVE_DF===
Filesystem     1024-blocks    Used Available Capacity Mounted on
/dev/vda1        41147328 8123456  31234567      20% /
`

func TestParseFullFixture(t *testing.T) {
	st, err := parse(fixtureOK)
	if err != nil {
		t.Fatalf("解析 fixture 失败: %v", err)
	}

	// 第一段 total=9650 idle=8100；第二段 total=9900 idle=8200。
	// dTotal=250, dIdle=100 → cpu = (1-100/250)*100 = 60%。
	if st.CPUPercent != 60 {
		t.Fatalf("CPU 使用率 = %v, want 60", st.CPUPercent)
	}
	if st.MemTotal != 8048124*1024 {
		t.Fatalf("内存总量换算错误: %d", st.MemTotal)
	}
	if st.MemAvailable != 4000000*1024 {
		t.Fatalf("可用内存应取 MemAvailable: %d", st.MemAvailable)
	}
	if st.DiskTotal != 41147328*1024 || st.DiskUsage != 8123456*1024 {
		t.Fatalf("磁盘字节换算错误: total=%d usage=%d", st.DiskTotal, st.DiskUsage)
	}
}

func TestParseMemAvailableFallback(t *testing.T) {
	// 老旧内核无 MemAvailable，回退 MemFree+Buffers+Cached。
	out := strings.Replace(fixtureOK, "MemAvailable:    4000000 kB\n", "", 1)
	st, err := parse(out)
	if err != nil {
		t.Fatalf("回退场景解析失败: %v", err)
	}
	want := int64((1200000 + 200000 + 2100000) * 1024)
	if st.MemAvailable != want {
		t.Fatalf("MemAvailable 回退值 = %d, want %d", st.MemAvailable, want)
	}
}

func TestParseCPUClampAndIdle(t *testing.T) {
	// 完全空闲：增量全部落在 idle。
	idle := `===DOCKHIVE_PROCSTAT===
cpu  100 0 0 900 0 0 0 0 0 0
cpu  100 0 0 950 0 0 0 0 0 0
===DOCKHIVE_MEMINFO===
MemTotal:        1000000 kB
MemAvailable:     500000 kB
===DOCKHIVE_DF===
Filesystem 1024-blocks Used Available Capacity Mounted on
/dev/vda1    1000000  100   999900       1% /
`
	st, err := parse(idle)
	if err != nil {
		t.Fatalf("空闲场景解析失败: %v", err)
	}
	if st.CPUPercent != 0 {
		t.Fatalf("空闲 CPU 应为 0, got %v", st.CPUPercent)
	}
}

func TestParseErrors(t *testing.T) {
	cases := map[string]string{
		"缺少 marker":     "cpu  1 0 0 1 0 0 0 0 0 0\n",
		"只有一段 procstat": "===DOCKHIVE_PROCSTAT===\ncpu  1 0 0 1 0 0 0 0 0 0\n===DOCKHIVE_MEMINFO===\nMemTotal: 1000 kB\nMemAvailable: 500 kB\n===DOCKHIVE_DF===\nFilesystem 1024-blocks Used Available Capacity Mounted on\n/dev/vda1 1000 100 900 10% /\n",
		"jiffies 无增量": strings.Replace(fixtureOK,
			"cpu  1100 200 350 8100 100 0 50 0 0 0",
			"cpu  1000 200 300 8000 100 0 50 0 0 0", 1),
		"缺少 MemTotal": strings.Replace(fixtureOK, "MemTotal:        8048124 kB\n", "", 1),
		"缺少 df 数据行": strings.Replace(fixtureOK,
			"/dev/vda1        41147328 8123456  31234567      20% /\n", "", 1),
	}
	for name, out := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := parse(out); err == nil {
				t.Fatalf("%s 应返回解析错误", name)
			}
		})
	}
}

func TestBuildScriptShape(t *testing.T) {
	cmd := buildScript()
	for _, want := range []string{
		"/proc/stat", "/proc/meminfo", "df -Pk /",
		"===DOCKHIVE_PROCSTAT===", "===DOCKHIVE_MEMINFO===", "===DOCKHIVE_DF===",
		"sleep 0.3",
	} {
		if !strings.Contains(cmd, want) {
			t.Fatalf("采集脚本缺少 %q: %s", want, cmd)
		}
	}
}

type fakeRunner struct {
	out string
	err error
	got string
}

func (f *fakeRunner) RunCommandContext(ctx context.Context, _ *model.Node, cmd string) (string, error) {
	f.got = cmd
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return f.out, f.err
}

func TestCollectSuccessAndTimeout(t *testing.T) {
	r := &fakeRunner{out: fixtureOK}
	st, err := Collect(context.Background(), r, &model.Node{Mode: model.NodeModeSSH})
	if err != nil {
		t.Fatalf("Collect 失败: %v", err)
	}
	if st == nil || st.CPUPercent != 60 {
		t.Fatalf("Collect 结果异常: %+v", st)
	}
	if !strings.Contains(r.got, "df -Pk /") {
		t.Fatalf("未通过 runner 执行采集脚本: %s", r.got)
	}

	wantErr := errors.New("ssh session closed")
	if _, err := Collect(context.Background(), &fakeRunner{err: wantErr}, &model.Node{}); !errors.Is(err, wantErr) {
		t.Fatalf("runner 错误应原样返回, got %v", err)
	}

	// ctx 已取消时必须快速失败，不允许挂住采样循环。
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	if _, err := Collect(cancelled, &fakeRunner{out: fixtureOK}, &model.Node{}); err == nil {
		t.Fatal("已取消的 ctx 应导致 Collect 失败")
	}
	if time.Since(start) > time.Second {
		t.Fatal("ctx 取消后 Collect 未及时返回")
	}
}
