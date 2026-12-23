// Tab-local PENDING entries can be copied. Serialize the first announcement
// per attempt across the origin, including when the 200 replay arrives first.
// Only the opaque attempt ID is shared. Never store the QR or scan token here.
export function claimOpening(attempt: string, isCurrent: () => boolean) {
  return new Promise<boolean>((resolve, reject) => {
    const open = indexedDB.open('ssc-exit-openings', 1);
    open.onupgradeneeded = () => open.result.createObjectStore('attempts');
    open.onerror = () => reject(open.error);
    open.onsuccess = () => {
      const db = open.result;
      let tx: IDBTransaction;
      try {
        tx = db.transaction('attempts', 'readwrite');
      } catch (error) {
        return reject(error);
      } finally {
        db.close();
      }
      const attempts = tx.objectStore('attempts');
      const read = attempts.getKey(attempt);
      let first = false;
      read.onsuccess = () => {
        try {
          if (!isCurrent()) return;
          first = read.result === undefined;
          if (first) attempts.add(true, attempt);
        } catch {
          tx.abort();
        }
      };
      // A successful request can still be rolled back by the transaction.
      tx.oncomplete = () => resolve(first);
      tx.onabort = () => reject(tx.error);
    };
  });
}
