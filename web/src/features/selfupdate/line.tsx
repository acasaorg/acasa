import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import type { ReactNode } from "react";
import { FormattedMessage } from "react-intl";

import type { Updates } from "../../api";
import { updates } from "../../server";
import { plain, Result } from "./result";

/** What an admin should know about updates without asking. Usually nothing. */
export function UpdateLine() {
  const { data: now } = useQuery(updates);
  if (!now) return null;
  if (now.result) return <Result result={now.result} />;
  const news = newsOf(now);
  return (
    news && (
      <p className="flex flex-wrap items-baseline gap-x-4 gap-y-2">
        <span>{news}</span>
        <Link to="/updates" className="py-2 font-semibold text-act underline">
          <FormattedMessage id="updateShow" />
        </Link>
      </p>
    )
  );
}

function newsOf({ offer, withdrawn, overdue }: Updates): ReactNode {
  if (withdrawn) return <FormattedMessage id="updateWithdrawn" />;
  // One that didn't work here isn't announced again.
  if (offer && !offer.went_back) {
    return (
      <>
        <FormattedMessage id="updateNew" values={{ version: plain(offer.version) }} />
        {offer.security && (
          <>
            {" "}
            <strong>
              <FormattedMessage id="updateSecurity" />
            </strong>
          </>
        )}
      </>
    );
  }
  return overdue && <FormattedMessage id="updateOverdue" />;
}
