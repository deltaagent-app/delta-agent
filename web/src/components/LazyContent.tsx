import { Component, Suspense, type ReactNode } from "react";
import { Button } from "@astryxdesign/core/Button";
import { EmptyState } from "./EmptyState";
import { t } from "../i18n";

/** Keep a chunk failure local, including when a server update retires its URL. */
export class LazyContent extends Component<{ children: ReactNode; pending: ReactNode }> {
  state = { failed: false };

  static getDerivedStateFromError() {
    return { failed: true };
  }

  render() {
    if (this.state.failed) {
      return (
        <div role="alert">
          <EmptyState
            compact
            title={t("lazyContent.failed")}
            action={<Button label={t("lazyContent.reload")} size="sm" onClick={() => window.location.reload()} />}
          />
        </div>
      );
    }
    return <Suspense fallback={this.props.pending}>{this.props.children}</Suspense>;
  }
}
