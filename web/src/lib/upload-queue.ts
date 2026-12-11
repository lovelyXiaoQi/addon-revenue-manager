/*
 * 上传排队：同一时间只传一个文件（服务端每个用户只许一片在传），多的按加进来的先后等着。不依赖 React，页面用
 * useSyncExternalStore 订阅 snapshot()。
 *
 * 每一项有个 key（上传位：资源包、某个图位、一张详情插图），同一个 key 再加一项时先取消旧的。一项结束后：
 * - 完成：等 onSettled（页面重新取提交、把插图放进详情）做完，再从队列里拿掉——这时上传位上已经是服务端的文件了；
 * - 取消：马上拿掉；
 * - 不合格、失败：留着，上传位上显示原因，直到选了别的文件或点了关掉；
 * - 中断：留着，可以继续（排回队里，先问服务端收到多少）或取消。中断的不挡后面的。
 */
import type { ChunkedUpload, UploadOutcome, UploadSnapshot } from './chunked-upload.ts'

/** 队列里一项的状态：queued 排队；active 正在传；interrupted、rejected、failed 停下了。 */
export type QueueState = 'queued' | 'active' | 'interrupted' | 'rejected' | 'failed'

export type QueueItem = {
  key: string
  name: string
  size: number
  state: QueueState
  /** 排在第几个（queued 时，从 1 起）。 */
  position: number | null
  progress: UploadSnapshot
}

type Entry<F> = {
  key: string
  name: string
  upload: ChunkedUpload<F>
  state: QueueState
  resume: boolean
  onSettled?: (outcome: UploadOutcome<F>) => void | Promise<void>
}

export class UploadQueue<F = unknown> {
  private entries: Entry<F>[] = []
  private listeners = new Set<() => void>()
  private view: readonly QueueItem[] = []
  private running = false

  /** 订阅变化（useSyncExternalStore）。 */
  subscribe = (listener: () => void): (() => void) => {
    this.listeners.add(listener)
    return () => this.listeners.delete(listener)
  }

  /** 现在的样子（不变的数组：没变时是同一个对象）。 */
  snapshot = (): readonly QueueItem[] => this.view

  /** 有没有在传、在排队的（离开页面前要拦一下）。 */
  get busy(): boolean {
    return this.entries.some((e) => e.state === 'queued' || e.state === 'active')
  }

  /**
   * 加一项。upload 建的时候 onChange 接 queue.changed（进度才会推给页面）；同一个 key 已有的先取消。
   * onSettled 在这一项结束时调用（完成、不合格、失败、取消、中断都调）。
   */
  add(key: string, name: string, upload: ChunkedUpload<F>, onSettled?: (outcome: UploadOutcome<F>) => void | Promise<void>): void {
    const old = this.entries.find((e) => e.key === key)
    if (old) {
      this.entries = this.entries.filter((e) => e !== old)
      void old.upload.cancel()
    }
    this.entries.push({ key, name, upload, state: 'queued', resume: false, onSettled })
    this.publish()
    void this.pump()
  }

  /** 中断的那一项排回队里接着传。 */
  resume(key: string): void {
    const entry = this.entries.find((e) => e.key === key)
    if (!entry || entry.state !== 'interrupted') return
    entry.state = 'queued'
    entry.resume = true
    // 排到队尾：正在等的先传
    this.entries = [...this.entries.filter((e) => e !== entry), entry]
    this.publish()
    void this.pump()
  }

  /** 取消（排着的、正在传的、中断的都行）并拿掉。 */
  cancel(key: string): void {
    const entry = this.entries.find((e) => e.key === key)
    if (!entry) return
    this.entries = this.entries.filter((e) => e !== entry)
    this.publish()
    void entry.upload.cancel()
  }

  /** 拿掉一项停下了的（不合格、失败的原因看过了）。 */
  dismiss(key: string): void {
    const before = this.entries.length
    this.entries = this.entries.filter((e) => e.key !== key || e.state === 'queued' || e.state === 'active')
    if (this.entries.length !== before) this.publish()
  }

  /** 全部取消（离开页面时）。 */
  cancelAll(): void {
    const all = this.entries
    this.entries = []
    this.publish()
    for (const e of all) void e.upload.cancel()
  }

  /** 进度变了（交给每个 ChunkedUpload 的 onChange）。 */
  changed = (): void => {
    this.publish()
  }

  private publish() {
    let position = 0
    this.view = this.entries.map((e) => ({
      key: e.key,
      name: e.name,
      size: e.upload.snapshot.total,
      state: e.state,
      position: e.state === 'queued' ? ++position : null,
      progress: e.upload.snapshot,
    }))
    for (const listener of this.listeners) listener()
  }

  private async pump(): Promise<void> {
    if (this.running) return
    this.running = true
    try {
      for (;;) {
        const entry = this.entries.find((e) => e.state === 'queued')
        if (!entry) return
        entry.state = 'active'
        this.publish()
        const outcome = await (entry.resume ? entry.upload.resume() : entry.upload.start())
        await this.settle(entry, outcome)
      }
    } finally {
      this.running = false
    }
  }

  private async settle(entry: Entry<F>, outcome: UploadOutcome<F>) {
    const present = this.entries.includes(entry)
    if (present) {
      if (outcome.kind === 'interrupted') entry.state = 'interrupted'
      else if (outcome.kind === 'rejected') entry.state = 'rejected'
      else if (outcome.kind === 'failed') entry.state = 'failed'
      this.publish()
    }
    try {
      await entry.onSettled?.(outcome)
    } catch {
      // 页面那边的事（重新取提交）失败了不影响后面的上传
    }
    if (outcome.kind === 'done' || outcome.kind === 'cancelled') {
      if (this.entries.includes(entry)) {
        this.entries = this.entries.filter((e) => e !== entry)
        this.publish()
      }
    }
  }
}
