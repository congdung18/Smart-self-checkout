import { config, record } from './checkout';
import { type Pending, validBarcode } from './exit-api';

type Open = { state: 'OPEN'; attempt_id: string };
type Saved = Open | (Pending & { state: 'PENDING' });
const storageKey = JSON.stringify(['ssc-exit', config.api, config.store]);

export const exitStorage = {
  read(): Saved | null {
    const raw = window.sessionStorage.getItem(storageKey);
    if (raw === null) return null;
    const { state, attempt_id, idempotency_key, scan_token, scanned_barcodes } =
      record(JSON.parse(raw));
    if (state === 'OPEN' && typeof attempt_id === 'string' && attempt_id.trim())
      return { state, attempt_id };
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
      return { state, idempotency_key, scan_token, scanned_barcodes };
    }
    throw Error('Phiên kiểm tra không hợp lệ.');
  },
  save(entry: Saved) {
    window.sessionStorage.setItem(storageKey, JSON.stringify(entry));
  },
  clear() {
    window.sessionStorage.removeItem(storageKey);
  },
};
