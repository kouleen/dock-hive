// Package metrics 维护节点/容器资源指标的进程内有界历史（环形缓冲）。
// 历史仅存内存：进程重启后曲线清空属预期行为，告警规则与事件另由 SQLite 持久化，
// 二者构成「曲线内存态 + 告警持久态」的混合存储，不引入任何重型时序库。
package metrics

// ringBuffer 定长泛型环形缓冲：append 超容量后覆盖最旧元素，
// snapshot 始终按「最旧 → 最新」顺序返回拷贝。
// 采用 head/size 下标实现，追加路径零分配、内存严格有界。
type ringBuffer[T any] struct {
	data []T
	// head 最旧元素的下标；size 当前元素个数（未满时 head 恒为 0）。
	head int
	size int
	cap  int
}

// newRingBuffer 创建缓冲。容量安全策略（minCapacity/maxCapacity）由 Engine 统一收口，
// 这里只做结构性防御：容量至少为 1，避免零值 make 出永远不可写的缓冲并在下标处 panic。
func newRingBuffer[T any](capacity int) *ringBuffer[T] {
	if capacity < 1 {
		capacity = 1
	}
	return &ringBuffer[T]{
		data: make([]T, capacity),
		cap:  capacity,
	}
}

// append 追加一个元素；缓冲已满时淘汰最旧元素。
func (r *ringBuffer[T]) append(v T) {
	if r.size < r.cap {
		r.data[(r.head+r.size)%r.cap] = v
		r.size++
		return
	}
	// 已满：写入位即最旧元素所在位，随后 head 前移一格。
	r.data[r.head] = v
	r.head = (r.head + 1) % r.cap
}

// snapshot 按最旧到最新顺序返回元素拷贝，调用方修改返回切片不影响缓冲内部。
func (r *ringBuffer[T]) snapshot() []T {
	out := make([]T, r.size)
	for i := 0; i < r.size; i++ {
		out[i] = r.data[(r.head+i)%r.cap]
	}
	return out
}

// len 返回当前元素个数，恒不超过容量。
func (r *ringBuffer[T]) len() int { return r.size }
