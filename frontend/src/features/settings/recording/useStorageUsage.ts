import { useEffect, useState } from 'react';
import { fetchStorageUsage, type StorageUsage } from '../../../api/client';

// Per-drive disk usage backs the free/total readout and the cap-exceeds-drive warning.
// Fetched on mount, re-fetched before a save that changes the storage settings (so what it would
// delete is worked out from what is stored now) and after one (so a newly added drive gets stat'd) —
// the parent calls refreshUsage() in its onSave.
export function useStorageUsage(): {
  usage: StorageUsage | null;
  // Resolves to the new usage, or to null when it couldn't be read. `folders` are ones that aren't
  // saved yet, whose drives' sizes the usage should say too.
  refreshUsage: (folders?: readonly string[]) => Promise<StorageUsage | null>;
} {
  // Live per-drive disk usage that backs the free/total readout + the cap-exceeds-drive
  // warning. usage is keyed by path at render.
  const [usage, setUsage] = useState<StorageUsage | null>(null);

  const refreshUsage = async (folders?: readonly string[]): Promise<StorageUsage | null> => {
    try {
      const read = await fetchStorageUsage(folders);
      setUsage(read);
      return read;
    } catch {
      return null; // leave the prior usage; the readout degrades to em dashes
    }
  };

  useEffect(() => {
    void refreshUsage();
  }, []);

  return { usage, refreshUsage };
}
