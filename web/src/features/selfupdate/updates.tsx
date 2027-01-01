import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useState } from "react";
import { FormattedMessage, useIntl } from "react-intl";

import {
  type Job,
  lookForUpdates,
  setUpdateSettings,
  startUpdate,
  stopUpdate,
  type UpdateOffer,
  type Updates,
} from "../../api";
import { ask, Refused, updates } from "../../server";
import { useInside } from "../../shell/inside";
import { Page } from "../../shell/page";
import { size } from "../../texts/format";
import { useProblemText } from "../../texts/problems";
import { Ago } from "../../ui/ago";
import { Button } from "../../ui/button";
import { Cancel, Dialog } from "../../ui/dialog";
import { PasswordField } from "../../ui/field";
import { Problem, useForm } from "../../ui/form";
import { Card } from "../../ui/card";
import { focusTitle } from "../../ui/title";
import { plain, Result } from "./result";

/** Everything about new versions of acasa, for admins. */
export function UpdatesPage() {
  const say = useProblemText();
  const { data: now, error } = useQuery(updates);
  return (
    <Page title="navUpdates">
      {error && <Problem>{say(error)}</Problem>}
      {now && (
        <>
          {now.result && <Result result={now.result} />}
          <News now={now} />
          {looksAtAll(now) && <Looking now={now} />}
        </>
      )}
    </Page>
  );
}

const looksAtAll = ({ looks }: Updates) => looks !== "not_yet" && looks !== "own_build";

/** The installed version, and what there is instead. */
function News({ now }: { now: Updates }) {
  const say = useProblemText();
  const { job, offer, withdrawn, installed, result } = now;
  const isRunning = job && job.state !== "failed";
  // How it went back is in the result, with more words.
  const failed = job?.state === "failed" && !(job.error_code === "went_back" && result);
  return (
    <Card className="grid justify-items-start gap-4">
      {offer && !isRunning ? (
        <h3>
          <FormattedMessage id="updateNew" values={{ version: plain(offer.version) }} />
        </h3>
      ) : (
        !isRunning && <Nothing now={now} />
      )}
      <p className="text-on-surface-variant">
        <FormattedMessage id="updateInstalled" values={{ version: plain(installed) }} />
      </p>
      {withdrawn && (
        <Problem>
          <FormattedMessage id="updateWithdrawn" />
        </Problem>
      )}
      {failed && <Problem>{say(new Refused(job.error_code ?? ""))}</Problem>}
      {isRunning ? <Progress job={job} /> : offer && <Offer key={offer.version} offer={offer} />}
    </Card>
  );
}

function Nothing({ now }: { now: Updates }) {
  const id = (() => {
    if (now.looks === "not_yet") return "updateNotYet";
    if (now.looks === "own_build") return "updateOwnBuild";
    if (now.problem) return "updateUnknown";
    return now.worked_at ? "updateNone" : "updateNotLooked";
  })();
  return (
    <h3>
      <FormattedMessage id={id} />
    </h3>
  );
}

function Offer({ offer }: { offer: UpdateOffer }) {
  const intl = useIntl();
  const [isAsking, setAsking] = useState(false);
  const { news, security, went_back: wentBack, missing_bytes: missing } = offer;
  const language = intl.locale in news ? intl.locale : "en";
  return (
    <>
      {security && (
        <p className="font-semibold">
          <FormattedMessage id="updateSecurity" />
        </p>
      )}
      {/* Text that acasa has signed, and still only text. */}
      <p lang={language} className="max-w-[70ch] wrap-anywhere whitespace-pre-line">
        {news[language]}
      </p>
      <p className="max-w-[70ch] text-on-surface-variant">
        <FormattedMessage id="updateBefore" values={{ size: size(intl, offer.size_bytes) }} />
      </p>
      {wentBack && (
        <p className="font-semibold">
          <FormattedMessage id="updateWentBack" />
        </p>
      )}
      {missing > 0 ? (
        <Problem>
          <FormattedMessage id="updateNoSpace" values={{ size: size(intl, missing) }} />
        </Problem>
      ) : (
        <Button type="button" onClick={() => setAsking(true)}>
          <FormattedMessage id={wentBack ? "tryAgain" : "updateButton"} />
        </Button>
      )}
      {isAsking && <Ask version={offer.version} onClose={() => setAsking(false)} />}
    </>
  );
}

const ABOUT_PROOF = ["wrong_name_or_password"];

function Ask({ version, onClose }: { version: string; onClose: () => void }) {
  const { person } = useInside();
  const form = useForm({
    send: ({ proof = "" }) => ask(startUpdate({ body: { version, password: proof } })),
    changes: [updates.queryKey],
    onDone: onClose,
  });
  return (
    <Dialog
      title={<FormattedMessage id="updateTitle" values={{ version: plain(version) }} />}
      text={<FormattedMessage id="updateText" />}
      onClose={onClose}
      focusAfter={focusTitle}
    >
      <form className="grid gap-5" onSubmit={form.submit}>
        <input
          type="text"
          name="username"
          autoComplete="username"
          value={person.name}
          readOnly
          hidden
        />
        <PasswordField
          name="proof"
          label="passwordLabel"
          autoComplete="current-password"
          problem={form.about(ABOUT_PROOF)}
        />
        {form.rest(ABOUT_PROOF)}
        <div className="flex flex-wrap justify-end gap-3">
          <Cancel />
          <Button busy={form.isPending}>
            <FormattedMessage id="updateButton" />
          </Button>
        </div>
      </form>
    </Dialog>
  );
}

function Progress({ job }: { job: Job }) {
  const intl = useIntl();
  const say = useProblemText();
  const queries = useQueryClient();
  const stop = useMutation({
    mutationFn: () => ask(stopUpdate()),
    onSettled: () => queries.invalidateQueries({ queryKey: updates.queryKey }),
  });
  if (job.step === "installing") {
    return (
      <p aria-live="polite">
        <FormattedMessage id="updateInstalling" />
      </p>
    );
  }
  const { done, total } = job;
  const how = intl.formatMessage(
    { id: "updateProgress" },
    { done: size(intl, done), total: size(intl, total) },
  );
  return (
    <>
      <p aria-live="polite">
        <FormattedMessage id="updateDownloading" />
      </p>
      <div className="grid w-full max-w-md gap-2">
        <progress
          aria-label={intl.formatMessage({ id: "updateDownloading" })}
          aria-valuetext={how}
          value={done}
          max={total || 1}
          className="h-3 w-full appearance-none overflow-hidden rounded-full border-0 bg-surface-container-highest [&::-moz-progress-bar]:bg-primary [&::-webkit-progress-bar]:bg-surface-container-highest [&::-webkit-progress-value]:bg-primary"
        />
        {total > 0 && <p className="text-sm text-on-surface-variant">{how}</p>}
      </div>
      {stop.error && <Problem>{say(stop.error)}</Problem>}
      <Button look="quiet" busy={stop.isPending} onClick={() => !stop.isPending && stop.mutate()}>
        <FormattedMessage id="updateStop" />
      </Button>
    </>
  );
}

/** When acasa looked, why it couldn't, and whether it looks by itself. */
function Looking({ now }: { now: Updates }) {
  const queries = useQueryClient();
  const say = useProblemText();
  const change = {
    onSuccess: (next: Updates) => queries.setQueryData(updates.queryKey, next),
  };
  const look = useMutation({ mutationFn: () => ask(lookForUpdates()), ...change });
  const daily = useMutation({
    mutationFn: (on: boolean) => ask(setUpdateSettings({ body: { daily: on } })),
    ...change,
  });
  const isDaily = daily.isPending ? daily.variables : now.looks === "daily";
  const problem = look.error ?? daily.error;
  return (
    <Card className="grid justify-items-start gap-4">
      <h3>
        <FormattedMessage id="updateLookTitle" />
      </h3>
      <div className="grid gap-1" aria-live="polite">
        {now.problem && (
          <p className="max-w-[70ch] text-problem">
            <Why now={now} />
          </p>
        )}
        {now.looked_at && (
          <p className="text-on-surface-variant">
            <FormattedMessage
              id="updateLooked"
              values={{ ago: <Ago key={now.looked_at} since={now.looked_at} /> }}
            />
          </p>
        )}
        {now.problem && now.worked_at && (
          <p className="text-on-surface-variant">
            <FormattedMessage
              id="updateLookedWell"
              values={{ ago: <Ago key={now.worked_at} since={now.worked_at} /> }}
            />
          </p>
        )}
      </div>
      {problem && <Problem>{say(problem)}</Problem>}
      <Button look="quiet" busy={look.isPending} onClick={() => !look.isPending && look.mutate()}>
        <FormattedMessage id="updateLook" />
      </Button>
      <div className="grid gap-1">
        <label className="flex min-h-11 items-center gap-3 font-semibold">
          <input
            type="checkbox"
            className="size-5 accent-primary"
            checked={isDaily}
            onChange={(e) => daily.mutate(e.target.checked)}
          />
          <FormattedMessage id="updateDaily" />
        </label>
        <p className="text-sm text-on-surface-variant">
          <FormattedMessage id="updateDailyHelp" />
        </p>
      </div>
    </Card>
  );
}

function Why({ now }: { now: Updates }): ReactNode {
  const intl = useIntl();
  // The clock of the server, and not the one of this device.
  const time = intl.formatDate(now.now, { dateStyle: "long", timeStyle: "short" });
  switch (now.problem) {
    case "untrusted":
      return <FormattedMessage id="updateUntrusted" />;
    case "ended":
      return <FormattedMessage id="updateEnded" values={{ time }} />;
    case "clock":
      return <FormattedMessage id="updateClock" values={{ time }} />;
    case "unreachable":
      return <FormattedMessage id="updateUnreachable" />;
    default: // a newer server knows more reasons
      return <FormattedMessage id="errorGeneral" />;
  }
}
