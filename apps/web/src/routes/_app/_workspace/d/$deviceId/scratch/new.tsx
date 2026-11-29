import { createFileRoute, Link, useNavigate, useRouter } from "@tanstack/react-router";
import { LoaderIcon } from "lucide-react";
import { useEffect, useState } from "react";
import { CenteredMessage } from "@/components/centered-message";
import { useDevice } from "@/components/device-context";
import { deviceName, scratchProject, startScratch } from "@/components/scratch";
import { Button } from "@/components/ui/button";
import { parseScratchSearch, scratchStart, startOnce } from "@/lib/scratch-link";
import { errorMessage } from "@/lib/utils";

/**
 * Starts a Scratch thread on the device and opens it, replacing this page in
 * history so Back doesn't start another. ?kind=terminal opens a shell;
 * ?prompt= sends a claude thread its first message.
 */
export const Route = createFileRoute("/_app/_workspace/d/$deviceId/scratch/new")({
  validateSearch: parseScratchSearch,
  component: NewScratch,
});

function NewScratch() {
  const entry = useDevice();
  const search = Route.useSearch();
  const navigate = useNavigate();
  const router = useRouter();
  // The history entry this page opened on, taken once: while it navigates to
  // the thread, the router's location is already the thread's, and that must
  // not count as a new link to start.
  const [entryKey] = useState(() => router.state.location.state.__TSR_key ?? router.state.location.href);
  const [error, setError] = useState<string | null>(null);
  const [attempt, setAttempt] = useState(0);
  const { kind, prompt } = scratchStart(search);
  const loaded = entry.projects.data !== undefined;
  const hasScratch = !!scratchProject(entry);

  useEffect(() => {
    if (!loaded || !hasScratch) return;
    let live = true;
    startOnce(`${entryKey}:${attempt}`, () => startScratch(entry, kind, prompt)).then(
      (t) => {
        if (live) void navigate({ to: "/d/$deviceId/t/$threadId", params: { deviceId: entry.deviceId, threadId: t.id }, replace: true });
      },
      (e) => {
        if (live) setError(errorMessage(e));
      },
    );
    return () => {
      live = false;
    };
    // entry changes with every data update; the key, attempt and readiness decide a start.
  }, [entryKey, attempt, loaded, hasScratch]);

  const back = (
    <Button variant="outline" size="sm" asChild>
      <Link to="/d/$deviceId" params={{ deviceId: entry.deviceId }}>
        Back to {deviceName(entry)}
      </Link>
    </Button>
  );
  if (loaded && !hasScratch) {
    return <CenteredMessage title="No Scratch here" body={`${deviceName(entry)} doesn't have Scratch yet; update its daemon.`}>{back}</CenteredMessage>;
  }
  if (error) {
    return (
      <CenteredMessage title="Couldn't start a Scratch thread" body={error}>
        <div className="flex gap-2">
          <Button
            size="sm"
            onClick={() => {
              setError(null);
              setAttempt((n) => n + 1);
            }}
          >
            Try again
          </Button>
          {back}
        </div>
      </CenteredMessage>
    );
  }
  return (
    <div className="flex h-full items-center justify-center gap-2 text-muted-foreground">
      <LoaderIcon className="size-4 animate-spin" />
      Starting a Scratch thread on {deviceName(entry)}…
    </div>
  );
}
