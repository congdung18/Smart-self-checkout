import { config, record } from './checkout';
import { type Pending, validBarcode } from './exit-api';

type Open = { state: 'OPEN'; attempt_id: string };
type Rescan = { state: 'RESCAN'; order_id: string };
type Saved = Open | Rescan | (Pending & { state: 'PENDING' });
const storageKey = JSON.stringify(['ssc-exit', config.api, config.store]);

export class CorruptExitEntry extends Error {}

export const exitStorage = {
  read(): Saved | null {
    const raw = window.sessionStorage.getItem(storageKey);
    if (raw === null) return null;
    try {
      return validatedEntry(record(JSON.parse(raw)));
    } catch {
      throw new CorruptExitEntry();
    }
  },
  save(entry: Saved) {
    window.sessionStorage.setItem(
      storageKey,
      JSON.stringify(validatedEntry(entry)),
    );
  },
  clear() {
    window.sessionStorage.removeItem(storageKey);
  },
};

function validatedEntry(entry: Record<string, unknown>): Saved {
  const {
    state,
    attempt_id,
    order_id,
    idempotency_key,
    scan_token,
    scanned_barcodes,
  } = entry;
  if (state === 'OPEN' && typeof attempt_id === 'string' && attempt_id.trim())
    return { state, attempt_id };
  if (typeof order_id !== 'string' || !order_id.trim())
    throw new CorruptExitEntry();
  if (state === 'RESCAN') return { state, order_id };
  if (
    state === 'PENDING' &&
    typeof idempotency_key === 'string' &&
    idempotency_key.trim() &&
    typeof scan_token === 'string' &&
    scan_token.trim() &&
    Array.isArray(scanned_barcodes) &&
    scanned_barcodes.length &&
    scanned_barcodes.every(validBarcode)
  ) {
    return { state, order_id, idempotency_key, scan_token, scanned_barcodes };
  }
  throw new CorruptExitEntry();
}
