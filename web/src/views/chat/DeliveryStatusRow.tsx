import { t } from "../../i18n";

/** Inline status row shown when a send has not been confirmed by a transcript echo yet, with a real refresh action. */
export function DeliveryStatusRow({
  delivered,
  retrying = false,
  onRetry,
}: {
  delivered: boolean;
  retrying?: boolean;
  onRetry: () => void;
}) {
  return (
    <>
      <span role="status" className="text-ink-3">
        {t(delivered ? "chat-chatview.delivery_waiting_echo" : "chat-chatview.delivery_unconfirmed_refresh")}
      </span>
      <button
        type="button"
        disabled={retrying}
        aria-busy={retrying || undefined}
        data-testid="delivery-feedback-refresh"
        onClick={onRetry}
        className="whitespace-nowrap text-submeta font-medium text-ink-2 underline-offset-4 hover:text-ink hover:underline disabled:cursor-wait disabled:opacity-60 disabled:no-underline"
      >
        {t("chat-chatview.delivery_refresh")}
      </button>
    </>
  );
}
