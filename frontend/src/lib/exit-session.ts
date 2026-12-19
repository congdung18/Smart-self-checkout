import { uuid } from 'expo';
import { createStore } from 'zustand/vanilla';
import { ApiError } from './checkout';
import {
  exitApi,
  exitError,
  validBarcode,
  type Comparison,
  type Pending,
  type Product,
} from './exit-api';
import { exitStorage } from './exit-storage';

export type Unit = Product & { id: string; unreadable: boolean };
type Receipt = { qr: string; order: string; expires: number };
type Batch = { receipt: Receipt; products: Product[]; units: Unit[] };
type Scan = Batch & {
  key: string;
  token: string;
  deadline: number;
  read: string[];
};
export type ExitState =
  | { phase: 'RESTORING' | 'IDLE' | 'PREVIEWING' | 'BLOCKED'; message?: string }
  | (Batch & { phase: 'LOADING' | 'STARTING'; message?: string })
  | (Scan & { phase: 'MOVING' | 'PAUSED' | 'CLEARING' })
  | { phase: 'VERIFYING'; pending: Pending; batch?: Batch; message?: string }
  | { phase: 'MISMATCH'; rows: Comparison[]; batch?: Batch }
  | { phase: 'OPEN'; attempt: string; restored: boolean };

const expired = 'Mã ra cổng đã hết hạn.';
const storageError =
  'Không truy cập được phiên đã lưu. Hãy kiểm tra bộ nhớ trình duyệt rồi thử lại.';
const transient = (error: unknown) =>
  !(error instanceof ApiError) || error.status >= 500 || error.status === 408;

export function createExitSession(
  api = exitApi,
  storage = exitStorage,
  newId: () => string = uuid.v4,
) {
  const store = createStore<ExitState>(() => ({ phase: 'RESTORING' }));
  const current = store.getState;
  const transition = (next: ExitState) => store.setState(next, true);
  const idle = (message?: string) => transition({ phase: 'IDLE', message });
  const blocked = () => transition({ phase: 'BLOCKED', message: storageError });
  const load = (batch: Batch, message?: string) =>
    transition({
      phase: 'LOADING',
      receipt: batch.receipt,
      products: batch.products,
      units: batch.units,
      message,
    });
  let retryTimer: ReturnType<typeof setTimeout> | undefined;
  const retryDelayMs = 2000;
  function stop() {
    clearTimeout(retryTimer);
    transition({ phase: 'RESTORING' });
  }

  function restore() {
    stop();
    try {
      const saved = storage.read();
      if (!saved) return idle();
      if (saved.state === 'OPEN')
        return transition({
          phase: 'OPEN',
          attempt: saved.attempt_id,
          restored: true,
        });
      return verify(saved);
    } catch {
      blocked();
    }
  }

  function reset() {
    const { phase } = current();
    if (phase === 'VERIFYING' || phase === 'RESTORING' || phase === 'BLOCKED')
      return;
    try {
      storage.clear();
      idle();
    } catch {
      blocked();
    }
  }

  async function preview(input: string) {
    const qr = input.trim();
    if (!qr || current().phase !== 'IDLE') return;
    const waiting = { phase: 'PREVIEWING' } as const;
    transition(waiting);
    try {
      const receipt = await api.preview(qr);
      if (current() !== waiting) return;
      const products = await api.products();
      if (current() !== waiting) return;
      if (receipt.expires <= Date.now()) return idle(expired);
      load({ receipt: { ...receipt, qr }, products, units: [] });
    } catch (error) {
      if (current() === waiting) idle(exitError(error));
    }
  }

  function add(input: string) {
    const batch = current();
    if (batch.phase !== 'LOADING') return;
    const barcode = input.trim();
    if (barcode === batch.receipt.qr || !validBarcode(barcode))
      return load(batch, 'Mã vạch không hợp lệ.');
    const name =
      batch.products.find((p) => p.barcode === barcode)?.name ?? 'Mã nhập tay';
    const unit = { id: newId(), barcode, name, unreadable: false };
    load({ ...batch, units: [...batch.units, unit] });
  }

  function edit(id: string, action: 'remove' | 'toggle-read-error') {
    const batch = current();
    if (batch.phase !== 'LOADING') return;
    const units =
      action === 'remove'
        ? batch.units.filter((unit) => unit.id !== id)
        : batch.units.map((unit) =>
            unit.id === id ? { ...unit, unreadable: !unit.unreadable } : unit,
          );
    load({ ...batch, units });
  }

  async function start() {
    const batch = current();
    if (batch.phase !== 'LOADING' || !batch.units.length) return;
    if (batch.receipt.expires <= Date.now()) return idle(expired);
    const waiting = { ...batch, phase: 'STARTING' } as const;
    transition(waiting);
    try {
      const key = newId();
      const scan = await api.start(batch.receipt.qr, key);
      if (current() !== waiting) return;
      transition({ ...batch, ...scan, key, phase: 'MOVING', read: [] });
    } catch (error) {
      if (current() !== waiting) return;
      if (transient(error))
        load(batch, 'Chưa khởi động được. Hãy bắt đầu lại băng chuyền.');
      else idle(exitError(error));
    }
  }

  function readUnit(id: string, source: 'reader' | 'reposition' = 'reader') {
    const scan = current();
    if (scan.phase !== 'MOVING' && scan.phase !== 'PAUSED') return;
    if ((source === 'reposition') !== (scan.phase === 'PAUSED')) return;
    const unit = scan.units[scan.read.length];
    if (unit.id !== id) return;
    if (scan.phase === 'MOVING' && unit.unreadable)
      return transition({ ...scan, phase: 'PAUSED' });
    transition({
      ...scan,
      phase: 'CLEARING',
      read: [...scan.read, unit.barcode],
    });
  }

  function cleared(id: string) {
    const scan = current();
    if (scan.phase !== 'CLEARING' || scan.units[scan.read.length - 1].id !== id)
      return;
    if (scan.read.length < scan.units.length)
      return transition({ ...scan, phase: 'MOVING' });
    const pending = {
      idempotency_key: scan.key,
      scan_token: scan.token,
      scanned_barcodes: scan.read,
    };
    return verify(pending, {
      receipt: scan.receipt,
      products: scan.products,
      units: [],
    });
  }

  // Each async operation owns one snapshot. Late replies cannot affect a new session.
  async function verify(pending: Pending, batch?: Batch) {
    const waiting = { phase: 'VERIFYING', pending, batch } as const;
    transition(waiting);
    try {
      storage.save({ ...pending, state: 'PENDING' });
    } catch {
      return scheduleRetry(storageError);
    }
    try {
      const result = await api.finish(pending);
      if (current() !== waiting) return;
      if (batch && result.order !== batch.receipt.order)
        return scheduleRetry('Máy chủ trả về đơn hàng khác.');
      if (result.matched) {
        storage.save({ state: 'OPEN', attempt_id: result.attempt });
        transition({ phase: 'OPEN', attempt: result.attempt, restored: false });
      } else {
        storage.clear();
        transition({ phase: 'MISMATCH', rows: result.rows, batch });
      }
    } catch (error) {
      if (current() !== waiting) return;
      if (transient(error))
        return scheduleRetry('Chưa nhận được kết quả. Đang thử lại…');
      try {
        storage.clear();
        idle(exitError(error));
      } catch {
        blocked();
      }
    }

    function scheduleRetry(message: string) {
      const retrying = { ...waiting, message };
      transition(retrying);
      retryTimer = setTimeout(() => {
        if (current() === retrying) void verify(pending, batch);
      }, retryDelayMs);
    }
  }

  function rescan() {
    const result = current();
    if (result.phase !== 'MISMATCH') return;
    if (!result.batch) return idle('Dán lại mã của cùng hóa đơn để tiếp tục.');
    if (result.batch.receipt.expires <= Date.now()) return idle(expired);
    load(result.batch);
  }
  return {
    store,
    restore,
    stop,
    reset,
    preview,
    add,
    edit,
    start,
    readUnit,
    cleared,
    rescan,
  };
}
export type ExitSession = ReturnType<typeof createExitSession>;
