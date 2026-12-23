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
import { claimOpening } from './exit-openings';
import { CorruptExitEntry, exitStorage } from './exit-storage';

export type Unit = Product & { id: string; unreadable: boolean };
type Receipt = { qr: string; order: string; expires: number; maxItems: number };
type Batch = {
  receipt: Receipt;
  products: Product[];
  units: Unit[];
  earliestExpiryMs: number;
  latestExpiryMs: number;
  wallCheckMs: number;
};
type Resume = Pick<Pending, 'order_id' | 'scanned_barcodes'>;
type Scan = Batch & {
  key: string;
  token: string;
  deadline: number;
  motionDeadlineMs: number;
  read: string[];
};
export type ExitState =
  | { phase: 'RESTORING' | 'PREVIEWING' | 'BLOCKED'; message?: string }
  | { phase: 'IDLE'; message?: string; resume?: Resume }
  | (Batch & {
      phase: 'LOADING' | 'STARTING';
      message?: string;
      checkingExpiry?: boolean;
    })
  | (Scan & { phase: 'MOVING' | 'PAUSED' | 'CLEARING' })
  | { phase: 'VERIFYING'; message?: string }
  | {
      phase: 'RETRY_FINISH';
      pending: Pending;
      batch?: Batch;
      message: string;
    }
  | {
      phase: 'MISMATCH';
      checkRescan?: () => Promise<number>;
      checkingExpiry?: boolean;
      message?: string;
      order: string;
      rows: Comparison[];
      batch?: Batch;
    }
  | { phase: 'OPEN'; attempt: string; restored: boolean; message?: string };

const storageError =
  'Không truy cập được phiên đã lưu. Hãy kiểm tra bộ nhớ trình duyệt rồi thử lại.';
const transient = (error: unknown) =>
  !(error instanceof ApiError) || error.status >= 500 || error.status === 408;

// The database sampled its clock between dispatch and receipt. Intersect those
// intervals for the same QR. A replayed finish can predate dispatch, so its
// checked_at can tighten only the upper bound.
function withQrDeadline(
  batch: Batch,
  serverTimeMs: number,
  sentAtMs?: number,
): Batch {
  const remaining = batch.receipt.expires - serverTimeMs;
  return {
    ...batch,
    earliestExpiryMs:
      sentAtMs === undefined
        ? batch.earliestExpiryMs
        : Math.max(batch.earliestExpiryMs, sentAtMs + remaining),
    latestExpiryMs: Math.min(
      batch.latestExpiryMs,
      performance.now() + remaining,
    ),
  };
}

function qrStatus(batch: Batch) {
  // Older backends return a validated preview without a database timestamp.
  // The first signed start supplies the clock sample on those deployments.
  if (batch.latestExpiryMs === Infinity) return 'valid';
  const now = performance.now();
  if (now >= batch.latestExpiryMs) return 'expired';
  // A suspended monotonic clock can lag behind the database after sleep.
  // The wall clock can request a fresh sample, but cannot expire a receipt.
  if (now < batch.earliestExpiryMs && Date.now() < batch.wallCheckMs)
    return 'valid';
  return 'uncertain';
}

const checkFailed = 'Chưa xác nhận được trạng thái mã ra cổng. Hãy thử lại.';

export function createExitSession(
  api = exitApi,
  storage = exitStorage,
  newId: () => string = uuid.v4,
  claim = claimOpening,
) {
  const store = createStore<ExitState>(() => ({ phase: 'RESTORING' }));
  const current = store.getState;
  const transition = (next: ExitState) => store.setState(next, true);
  const idle = (message?: string, resume?: Resume) =>
    transition({ phase: 'IDLE', message, resume });
  const blocked = () => transition({ phase: 'BLOCKED', message: storageError });
  let retryClear: { saved?: string; message?: string } | undefined;
  const load = (batch: Batch, message?: string) => {
    if (qrStatus(batch) === 'expired') {
      clearSession(expiredQRMessage);
      return false;
    }
    transition({
      phase: 'LOADING',
      receipt: batch.receipt,
      earliestExpiryMs: batch.earliestExpiryMs,
      latestExpiryMs: batch.latestExpiryMs,
      wallCheckMs: batch.wallCheckMs,
      products: batch.products,
      units: batch.units,
      message,
    });
    return true;
  };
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
    const removal = current().phase === 'BLOCKED' ? retryClear : undefined;
    stop();
    try {
      const saved = storage.read();
      retryClear = undefined;
      if (
        removal &&
        (!removal.saved || removal.saved === JSON.stringify(saved))
      )
        return clearSession(removal.message);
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
    retryClear = undefined;
    try {
      storage.clear();
      idle(message);
    } catch {
      // Retry the failed removal, not a restore of the cancelled receipt.
      retryClear = { message };
      try {
        retryClear.saved = JSON.stringify(storage.read());
      } catch {
        // Both operations can be unavailable until storage access returns.
      }
      blocked();
    }
  }

  async function refreshClock(
    batch: Batch,
    checkRescan?: () => Promise<number>,
  ) {
    const sentAtMs = performance.now();
    const sentWallMs = Date.now();
    const serverTime = checkRescan
      ? await checkRescan()
      : await api.serverTime().catch(() => undefined);
    if (serverTime === undefined) return batch;
    const remaining = batch.receipt.expires - serverTime;
    // A pre-sleep lower bound can be too late. Only trust the fresh request.
    return {
      ...batch,
      earliestExpiryMs: sentAtMs + remaining,
      latestExpiryMs: Math.min(
        batch.latestExpiryMs,
        performance.now() + remaining,
      ),
      wallCheckMs: sentWallMs + remaining,
    };
  }

  async function preview(input: string) {
    const qr = input.trim();
    const state = current();
    if (!qr || state.phase !== 'IDLE') return;
    const { resume } = state;
    const waiting = { phase: 'PREVIEWING' } as const;
    transition(waiting);
    const sentAtMs = performance.now();
    const sentWallMs = Date.now();
    let previewed: Awaited<ReturnType<typeof api.preview>>;
    try {
      previewed = await api.preview(qr);
    } catch (error) {
      if (current() !== waiting) return;
      if (resume && terminalPreviewOrder(qr, error) === resume.order_id)
        return clearSession(exitError(error));
      return idle(exitError(error), resume);
    }
    if (current() !== waiting) return;
    const { serverTime, ...receipt } = previewed;
    const remaining =
      serverTime === undefined ? Infinity : receipt.expires - serverTime;
    const latestExpiryMs = performance.now() + remaining;
    if (resume && receipt.order !== resume.order_id)
      return idle('Hãy dán mã của đúng hóa đơn đang quét.', resume);
    try {
      const products = await api.products();
      if (current() !== waiting) return;
      const units =
        resume?.scanned_barcodes.map((code) => unitFor(products, code)) ?? [];
      let batch: Batch = {
        receipt: { ...receipt, qr },
        earliestExpiryMs: serverTime === undefined ? 0 : sentAtMs + remaining,
        wallCheckMs: sentWallMs + remaining,
        latestExpiryMs,
        products,
        units,
      };
      // The catalog can finish loading after the validated receipt expires.
      if (qrStatus(batch) === 'uncertain') {
        batch = await refreshClock(batch);
        if (current() !== waiting) return;
      }
      const status = qrStatus(batch);
      if (status === 'expired') return clearSession(expiredQRMessage);
      if (status === 'uncertain') return idle(checkFailed, resume);
      load(batch);
    } catch (error) {
      if (current() === waiting) idle(exitError(error), resume);
    }
  }

  function unitFor(products: Product[], barcode: string): Unit {
    const name =
      products.find((p) => p.barcode === barcode)?.name ?? 'Mã nhập tay';
    return { id: newId(), barcode, name, unreadable: false };
  }

  // Recheck at the point of use too. A background tab may defer timers.
  async function editBatch(change: (batch: Batch) => boolean) {
    const batch = current();
    if (batch.phase !== 'LOADING' || batch.checkingExpiry) return false;
    const status = qrStatus(batch);
    if (status === 'valid') return change(batch);
    if (status === 'expired') {
      clearSession(expiredQRMessage);
      return false;
    }
    const waiting = { ...batch, checkingExpiry: true, message: undefined };
    transition(waiting);
    const updated = await refreshClock(batch);
    if (current() !== waiting) return false;
    const checked = qrStatus(updated);
    if (checked === 'valid') return change(updated);
    if (checked === 'expired') clearSession(expiredQRMessage);
    else load(updated, checkFailed);
    return false;
  }

  function checkLoading() {
    const batch = current();
    if (batch.phase !== 'LOADING') return;
    const status = qrStatus(batch);
    if (status === 'expired') return clearSession(expiredQRMessage);
    if (status === 'uncertain') return editBatch((updated) => load(updated));
  }

  function add(input: string) {
    return editBatch((batch) => {
      if (batch.units.length >= batch.receipt.maxItems) {
        load(batch);
        return false;
      }
      const barcode = input.trim();
      if (barcode === batch.receipt.qr || !validBarcode(barcode)) {
        load(batch, 'Mã vạch không hợp lệ.');
        return false;
      }
      const unit = unitFor(batch.products, barcode);
      return load({ ...batch, units: [...batch.units, unit] });
    });
  }

  function edit(id: string, action: 'remove' | 'toggle-read-error') {
    return editBatch((batch) => {
      const units =
        action === 'remove'
          ? batch.units.filter((unit) => unit.id !== id)
          : batch.units.map((unit) =>
              unit.id === id ? { ...unit, unreadable: !unit.unreadable } : unit,
            );
      return load({ ...batch, units });
    });
  }

  async function start() {
    const batch = current();
    if (
      batch.phase !== 'LOADING' ||
      batch.checkingExpiry ||
      !batch.units.length
    )
      return;
    if (qrStatus(batch) === 'expired') return clearSession(expiredQRMessage);
    if (batch.units.length > batch.receipt.maxItems) return;
    const waiting = { ...batch, phase: 'STARTING' } as const;
    transition(waiting);
    try {
      const key = newId();
      const sentAtMs = performance.now();
      const sentWallMs = Date.now();
      const { maxItems, startedAt, ...scan } = await api.start(
        batch.receipt.qr,
        key,
      );
      if (current() !== waiting) return;
      const observed = withQrDeadline(batch, startedAt, sentAtMs);
      if (batch.latestExpiryMs === Infinity)
        observed.wallCheckMs = sentWallMs + (batch.receipt.expires - startedAt);
      const receipt = { ...batch.receipt, maxItems };
      if (batch.units.length > maxItems) return load({ ...observed, receipt });
      transition({
        ...observed,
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
      earliestExpiryMs: scan.earliestExpiryMs,
      latestExpiryMs: scan.latestExpiryMs,
      wallCheckMs: scan.wallCheckMs,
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
  async function verify(pending: Pending, batch?: Batch, retries = 0) {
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
        const first = await claim(result.attempt, () => current() === waiting);
        if (current() !== waiting) return;
        let message: string | undefined;
        try {
          storage.save({ state: 'OPEN', attempt_id: result.attempt });
        } catch {
          // The shared claim already committed. Announce now: replaying the
          // surviving PENDING entry will see the claim and suppress duplicates.
          message =
            'Không lưu được xác nhận trên tab này. Tải lại trang sẽ kiểm tra lại kết quả.';
        }
        transition({
          phase: 'OPEN',
          attempt: result.attempt,
          restored: !first,
          message,
        });
      } else {
        const rescanBatch = batch && withQrDeadline(batch, result.checkedAt);
        storage.save({ state: 'RESCAN', order_id: result.order });
        transition({
          phase: 'MISMATCH',
          checkRescan: result.checkRescan,
          order: result.order,
          rows: result.rows,
          batch: rescanBatch,
        });
      }
    } catch {
      if (current() === waiting)
        pause('Không thể cập nhật phiên. Hãy kiểm tra bộ nhớ trình duyệt.');
    }
  }

  async function rescan() {
    const result = current();
    if (result.phase !== 'MISMATCH' || result.checkingExpiry) return;
    let batch = result.batch;
    if (batch && qrStatus(batch) === 'expired')
      return clearSession(expiredQRMessage);
    if (result.checkRescan || (batch && qrStatus(batch) === 'uncertain')) {
      const waiting = { ...result, checkingExpiry: true, message: undefined };
      transition(waiting);
      try {
        // A replay recovered from PENDING still has its signed scan token,
        // even when the refresh discarded the original QR and batch.
        if (batch) batch = await refreshClock(batch, result.checkRescan);
        else await result.checkRescan?.();
      } catch (error) {
        if (current() !== waiting) return;
        if (error instanceof ApiError) {
          const code = error.headers?.get('X-Exit-Error');
          if (error.status === 409 && code === 'EXIT_ALREADY_CONFIRMED')
            return clearSession(exitError(new ApiError(409, code)));
          if (error.status === 410 && code === 'EXIT_QR_EXPIRED')
            return clearSession(expiredQRMessage);
        }
        if (batch && qrStatus(batch) === 'expired')
          return clearSession(expiredQRMessage);
        return transition({ ...result, message: checkFailed });
      }
      if (current() !== waiting) return;
    }
    if (!batch) return resumeRescan(result.order);
    const status = qrStatus(batch);
    if (status === 'expired') return clearSession(expiredQRMessage);
    if (status === 'valid') return load({ ...batch, units: [] });
    transition({ ...result, batch, message: checkFailed });
  }
  return {
    store,
    restore,
    stop,
    reset,
    preview,
    checkLoading,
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
