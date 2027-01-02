import { FormattedMessage } from "react-intl";

import { deleteApp, type Job, type StoreAppDetail } from "../../api";
import { ask } from "../../server";
import { useInside } from "../../shell/inside";
import { Button } from "../../ui/button";
import { Cancel, Dialog } from "../../ui/dialog";
import { PasswordField } from "../../ui/field";
import { useForm } from "../../ui/form";
import { focusTitle } from "../../ui/title";

const ABOUT_PROOF = ["wrong_name_or_password"];

/** Asks for the password before an app goes with everything that was saved in it. */
export function DeleteApp({
  app,
  onBegun,
  onClose,
}: {
  app: StoreAppDetail;
  onBegun: (job: Job) => void;
  onClose: () => void;
}) {
  const { person } = useInside();
  const form = useForm({
    send: async ({ proof = "" }) =>
      onBegun(await ask(deleteApp({ path: { id: app.id }, body: { password: proof } }))),
    changes: [],
    onDone: onClose,
  });
  return (
    <Dialog
      title={<FormattedMessage id="appDeleteTitle" values={{ name: app.name }} />}
      text={<FormattedMessage id="appDeleteText" />}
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
          <Button type="submit" look="danger" busy={form.isPending}>
            <FormattedMessage id="appDeleteButton" />
          </Button>
        </div>
      </form>
    </Dialog>
  );
}
