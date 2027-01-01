import type { IntlShape } from "react-intl";

import type { Updates } from "../../api";
import { plain } from "./result";

/** What an admin should know about updates, if there is something. */
export function newsOf(
  intl: IntlShape,
  { offer, withdrawn, overdue }: Updates,
): string | undefined {
  if (withdrawn) return intl.formatMessage({ id: "updateWithdrawn" });
  // One that didn't work here isn't announced again.
  if (offer && !offer.went_back) {
    const isNew = intl.formatMessage({ id: "updateNew" }, { version: plain(offer.version) });
    return offer.security ? `${isNew} ${intl.formatMessage({ id: "updateSecurity" })}` : isNew;
  }
  return overdue ? intl.formatMessage({ id: "updateOverdue" }) : undefined;
}
