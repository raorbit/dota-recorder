// What the sidebar's status card says when the core reports that nothing is being recorded. Kept
// React-free so it unit-tests in plain Node (see recorder-problem.test.ts). The toast words the same
// reasons in internal/shell/notifier.go.
import type { RecorderProblem } from '../api/client';

export interface ProblemCard {
  readonly text: string;
  readonly detail: string;
  // Whether the Game State Integration page is where it gets fixed.
  readonly needsSetup: boolean;
}

function unrecordedDetail(reason: string): string {
  switch (reason) {
    case 'obsSetupFailed':
      return 'The recorder couldn’t set up its copy of OBS. Make sure drive C has free space and your antivirus isn’t blocking it, then restart Dota 2 Recorder.';
    case 'obsNotReady':
      return 'OBS has no picture or sound to record. Check the audio sources in Settings > Recording, then restart Dota 2 Recorder.';
    case 'obsNotRendering':
      return 'OBS can’t draw a picture, which usually means the graphics driver has a problem. Restart your PC.';
    case 'obsStartFailed':
      return 'OBS couldn’t start recording. Make sure the recordings folder exists and its drive has free space, then restart Dota 2 Recorder.';
    default:
      return 'OBS, which does the recording, isn’t running. Your antivirus may be blocking it. Quit Dota 2 Recorder from the tray and start it again.';
  }
}

export function problemCard(problem: RecorderProblem): ProblemCard {
  if (problem.reason === 'noMatchData') {
    return {
      text: 'No match data',
      detail:
        'Dota is running but isn’t sending match data, so your matches won’t be recorded until setup is finished.',
      needsSetup: true,
    };
  }
  return {
    text: 'Not recording',
    detail: `This match isn’t being recorded. ${unrecordedDetail(problem.reason)}`,
    needsSetup: false,
  };
}
