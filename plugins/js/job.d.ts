import { FsContext } from './contex';

// Options for config.AddJob. A mistake stops the start of the app.
export interface FsJobOptions {
  // Unique in the plugin, 1 to 100 letters, digits, - and _.
  name: string;

  // Five fields (minute, hour, day of the month, month, day of the week), or @hourly,
  // @daily, @weekly, @monthly or @yearly. If both days are set, one of them is enough,
  // but if one of them begins with *, such as */2, both must match.
  schedule: string;

  // A function of the default export. The run fails if it throws, or if its promise is
  // rejected or not settled within the timeout.
  run: (context: FsJobContext, job: FsJob) => unknown;

  // The name of a time zone, such as Europe/Berlin. Default: UTC.
  timezone?: string;

  // Seconds that a run can take, from 1 to 3600. Default: 60.
  timeout?: number;
}

export interface FsJob {
  name: string;
  // The time of the schedule for this run, or when somebody started it by hand.
  scheduledAt: Date;
  // When the last successful run started, or null.
  lastSuccessAt: Date | null;
}

// The context of a run, for $db(). It has no request, so that only User, which returns
// null, and Value can be called.
export type FsJobContext = FsContext;
