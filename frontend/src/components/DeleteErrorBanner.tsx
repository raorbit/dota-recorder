import { useLibraryStore } from '../store/library';
import './delete-error-banner.css';

// A dismissible bar across the top of the main column saying a recording or clip delete failed, and
// why. The store sets `deleteError` when a delete is refused or the core can't be reached, or when a
// delete the core queued behind its maintenance lock fails later (its delete.failed frame, kept for
// the next window when none was open), and reloads the list at the same time, so the rows on screen
// are what the core actually holds. Without this a
// failed delete changed nothing on screen and said nothing, which read as the click being ignored.
// Dismissing it clears the slice, and so does starting another delete. Error tone (--loss), unlike
// the amber low-disk banner, because the user's own action did not happen.
export function DeleteErrorBanner(): React.JSX.Element | null {
  const message = useLibraryStore((s) => s.deleteError);
  const setDeleteError = useLibraryStore((s) => s.setDeleteError);

  if (message === null) return null;

  return (
    <div className="deb-banner" role="alert">
      <span className="deb-icon" aria-hidden="true">
        !
      </span>
      <p className="deb-text">{message}</p>
      <button
        type="button"
        className="deb-dismiss"
        aria-label="Dismiss delete failure"
        onClick={() => setDeleteError(null)}
      >
        &#x2715;
      </button>
    </div>
  );
}
