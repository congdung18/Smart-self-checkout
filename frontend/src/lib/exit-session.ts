import { uuid } from 'expo';
import { createStore } from 'zustand/vanilla';
import { ApiError } from './checkout';
import {
  exitApi,
  InvalidExitResponse,
  exitError,
  expiredQRMessage,
  terminalPreviewOrder,
  scanLimit,
  validBarcode,
  type Comparison,
  type Pending,
  type Product,
} from './exit-api';
import { CorruptExitEntry, exitStorage } from './exit-storage';

export type Unit = Product & { id: string; unreadable: boolean };
type Receipt = { qr: string; order: string; expires: number; maxItems: number };
type Batch = {
  receipt: Receipt;
  products: Product[];
  units: Unit[];
  qrDeadlineMs?: number;
};
type Resume = Pick<Pending, 'order_id' | 'scanned_barcodes'>;
type ScannedBatch = Batch & { qrDeadlineMs: number };
type Scan = ScannedBatch & {
  key: string;
  token: string;
  deadline: number;
  motionDeadlineMs: number;
  read: string[];
};
export type ExitState =
  | { phase: 'RESTORING' | 'PREVIEWING' | 'BLOCKED'; message?: string }
  | { phase: 'IDLE'; message?: string; resume?: Resume }
  | (Batch & { phase: 'LOADING' | 'STARTING'; message?: string })
  | (Scan & { phase: 'MOVING' | 'PAUSED' | 'CLEARING' })
  | { phase: 'VERIFYING'; message?: string }
  | {
      phase: 'RETRY_FINISH';
      pending: Pending;
      batch?: ScannedBatch;
      message: string;
    }
  | {
      phase: 'MISMATCH';
      order: string;
      rows: Comparison[];
      batch?: ScannedBatch;
    }
  | { phase: 'OPEN'; attempt: string; restored: boolean };

const storageError =
  'Không truy cập được phiên đã lưu. Hãy kiểm tra bộ nhớ trình duyệt rồi thử lại.';
const transient = (error: unknown) =>
  !(error instanceof ApiError) || error.status >= 500 || error.status === 408;

// Each server timestamp gives an upper bound on expiry on our monotonic clock.
// A delayed response (including a replay) can only move that bound later.
// Keep the earliest bound for this QR, without charging it for request latency.
function withQrDeadline(batch: Batch, serverTimeMs: number): ScannedBatch {
  const bound = performance.now() + (batch.receipt.expires - serverTimeMs);
  return {
    ...batch,
    qrDeadlineMs: Math.min(batch.qrDeadlineMs ?? Infinity, bound),
  };
}

export function createExitSession(
  api = exitApi,
  storage = exitStorage,
  newId: () => string = uuid.v4,
) {
  const store = createStore<ExitState>(() => ({ phase: 'RESTORING' }));
  const current = store.getState;
  const transition = (next: ExitState) => store.setState(next, true);
  const idle = (message?: string, resume?: Resume) =>
    transition({ phase: 'IDLE', message, resume });
  const blocked = () => transition({ phase: 'BLOCKED', message: storageError });
  const load = (batch: Batch, message?: string) =>
    transition({
      phase: 'LOADING',
      receipt: batch.receipt,
      qrDeadlineMs: batch.qrDeadlineMs,
      products: batch.products,
      units: batch.units,
      message,
    });
  let retryTimer: ReturnType<typeof setTimeout> | undefined;
  const retryDelaysMs = [2000, 4000, 8000];
  function stop() {
    clearTimeout(retryTimer);
    transition({ phase: 'RESTORING' });
  }

  function resumeRescan(order_id: string) {
    idle('Dán lại mã của cùng hóa đơn để tiếp tục.', {
      order_id,
      scanned_barcodes: [],
    });
  }

  function restore() {
    stop();
    try {
      const saved = storage.read();
      if (!saved) return idle();
      if (saved.state === 'RESCAN') return resumeRescan(saved.order_id);
      if (saved.state === 'OPEN')
        return transition({
          phase: 'OPEN',
          attempt: saved.attempt_id,
          restored: true,
        });
      return verify(saved);
    } catch (error) {
      if (error instanceof CorruptExitEntry)
        return clearSession(
          'Phiên lưu bị hỏng. Hãy dán lại mã ra cổng để kiểm tra.',
        );
      blocked();
    }
  }

  function reset() {
    const { phase } = current();
    if (['VERIFYING', 'RETRY_FINISH', 'RESTORING', 'BLOCKED'].includes(phase))
      return;
    clearSession();
  }

  function clearSession(message?: string) {
    try {
      storage.clear();
      idle(message);
    } catch {
      blocked();
    }
  }

  async function preview(input: string) {
    const qr = input.trim();
    const state = current();
    if (!qr || state.phase !== 'IDLE') return;
    const { resume } = state;
    const waiting = { phase: 'PREVIEWING' } as const;
    transition(waiting);
    let receipt: Awaited<ReturnType<typeof api.preview>>;
    try {
      receipt = await api.preview(qr);
    } catch (error) {
      if (current() !== waiting) return;
      if (resume && terminalPreviewOrder(qr, error) === resume.order_id)
        return clearSession(exitError(error));
      return idle(exitError(error), resume);
    }
    if (current() !== waiting) return;
    if (resume && receipt.order !== resume.order_id)
      return idle('Hãy dán mã của đúng hóa đơn đang quét.', resume);
    try {
      const products = await api.products();
      if (current() !== waiting) return;
      const units =
        resume?.scanned_barcodes.map((code) => unitFor(products, code)) ?? [];
      load({ receipt: { ...receipt, qr }, products, units });
    } catch (error) {
      if (current() === waiting) idle(exitError(error), resume);
    }
  }

  function unitFor(products: Product[], barcode: string): Unit {
    const name =
      products.find((p) => p.barcode === barcode)?.name ?? 'Mã nhập tay';
    return { id: newId(), barcode, name, unreadable: false };
  }

  function add(input: string) {
    const batch = current();
    if (batch.phase !== 'LOADING') return;
    if (batch.units.length >= batch.receipt.maxItems) return;
    const barcode = input.trim();
    if (barcode === batch.receipt.qr || !validBarcode(barcode))
      return load(batch, 'Mã vạch không hợp lệ.');
    const unit = unitFor(batch.products, barcode);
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
    if (batch.units.length > batch.receipt.maxItems) return;
    const waiting = { ...batch, phase: 'STARTING' } as const;
    transition(waiting);
    try {
      const key = newId();
      const { maxItems, startedAt, ...scan } = await api.start(
        batch.receipt.qr,
        key,
      );
      if (current() !== waiting) return;
      const receipt = { ...batch.receipt, maxItems };
      if (batch.units.length > maxItems) return load({ ...batch, receipt });
      transition({
        ...withQrDeadline(batch, startedAt),
        receipt,
        ...scan,
        key,
        phase: 'MOVING',
        read: [],
      });
    } catch (error) {
      if (current() !== waiting) return;
      if (
        error instanceof InvalidExitResponse ||
        (error instanceof ApiError && [404, 429].includes(error.status))
      )
        return load(batch, exitError(error));
      if (transient(error))
        load(batch, 'Chưa khởi động được. Hãy bắt đầu lại băng chuyền.');
      else clearSession(exitError(error));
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
      order_id: scan.receipt.order,
      idempotency_key: scan.key,
      scan_token: scan.token,
      scanned_barcodes: scan.read,
    };
    return verify(pending, {
      receipt: scan.receipt,
      qrDeadlineMs: scan.qrDeadlineMs,
      products: scan.products,
      units: scan.units,
    });
  }

  function retryFinish() {
    const state = current();
    if (state.phase === 'RETRY_FINISH')
      return verify(state.pending, state.batch);
  }

  // Keep the original key and scan order until the server returns a definitive result.
  async function verify(pending: Pending, batch?: ScannedBatch, retries = 0) {
    const waiting = { phase: 'VERIFYING' } as const;
    transition(waiting);
    function pause(message: string) {
      transition({ phase: 'RETRY_FINISH', pending, batch, message });
    }

    function scheduleRetry(message: string) {
      const delay = retryDelaysMs[retries];
      if (delay === undefined) return pause(message);
      const retrying = { ...waiting, message: message + ' Đang thử lại…' };
      transition(retrying);
      retryTimer = setTimeout(() => {
        if (current() === retrying) void verify(pending, batch, retries + 1);
      }, delay);
    }

    try {
      storage.save({ ...pending, state: 'PENDING' });
    } catch {
      return scheduleRetry(
        'Không thể lưu lượt quét. Hãy kiểm tra bộ nhớ trình duyệt.',
      );
    }

    let result: Awaited<ReturnType<typeof api.finish>>;
    try {
      result = await api.finish(pending);
    } catch (error) {
      if (current() !== waiting) return;
      if (error instanceof InvalidExitResponse || error instanceof SyntaxError)
        return pause('Phản hồi không hợp lệ. Cổng vẫn đóng.');
      if (error instanceof ApiError && error.status === 404)
        return pause(
          exitError(error) + ' Hãy thử lại khi máy chủ bật chức năng này.',
        );
      if (transient(error)) return scheduleRetry('Chưa nhận được kết quả.');
      if (
        !(error instanceof ApiError) ||
        ![400, 403, 409, 410, 422].includes(error.status)
      )
        return pause('Chưa nhận được kết quả. Hãy thử xác minh lại sau.');
      if (error.status === 400) {
        const maxItems = scanLimit(error.headers);
        if (maxItems && pending.scanned_barcodes.length > maxItems) {
          try {
            storage.clear();
          } catch {
            return pause(storageError);
          }
          if (!batch) {
            const { order_id, scanned_barcodes } = pending;
            return idle(
              'Lô vượt giới hạn. Dán lại mã cùng hóa đơn để chỉnh sửa.',
              { order_id, scanned_barcodes },
            );
          }
          return load({ ...batch, receipt: { ...batch.receipt, maxItems } });
        }
      }
      return clearSession(exitError(error));
    }

    if (current() !== waiting) return;
    if (result.order !== pending.order_id)
      return pause('Máy chủ trả về đơn hàng khác. Cổng vẫn đóng.');
    try {
      if (result.matched) {
        storage.save({ state: 'OPEN', attempt_id: result.attempt });
        transition({ phase: 'OPEN', attempt: result.attempt, restored: false });
      } else {
        const rescanBatch = batch && withQrDeadline(batch, result.checkedAt);
        storage.save({ state: 'RESCAN', order_id: result.order });
        transition({
          phase: 'MISMATCH',
          order: result.order,
          rows: result.rows,
          batch: rescanBatch,
        });
      }
    } catch {
      pause('Không thể cập nhật phiên. Hãy kiểm tra bộ nhớ trình duyệt.');
    }
  }

  function rescan() {
    const result = current();
    if (result.phase !== 'MISMATCH') return;
    if (!result.batch) return resumeRescan(result.order);
    if (performance.now() >= result.batch.qrDeadlineMs)
      return clearSession(expiredQRMessage);
    load({ ...result.batch, units: [] });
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
    retryFinish,
    rescan,
  };
}
export type ExitSession = ReturnType<typeof createExitSession>;
