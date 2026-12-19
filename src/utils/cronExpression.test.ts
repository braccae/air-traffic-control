import { describe, it } from 'node:test';
import assert from 'node:assert/strict';
import {
  parseCronExpression,
  validateCronExpression,
  matchesCron,
  nextCronRun,
  cronMinuteSummary,
} from './cronExpression.ts';

function localDate(
  year: number,
  month: number,
  day: number,
  hour: number,
  minute: number
): Date {
  return new Date(year, month - 1, day, hour, minute, 0, 0);
}

describe('cron expression parsing', () => {
  it('parses a standard 5-field expression', () => {
    const parsed = parseCronExpression('*/15 2-4 * jan mon-fri');
    assert.deepEqual(parsed.minutes, [0, 15, 30, 45]);
    assert.deepEqual(parsed.hours, [2, 3, 4]);
    assert.deepEqual(parsed.months, [1]);
    assert.deepEqual(parsed.daysOfWeek, [1, 2, 3, 4, 5]);
  });

  it('normalizes day-of-week 7 to Sunday', () => {
    const parsed = parseCronExpression('0 0 * * 7');
    assert.deepEqual(parsed.daysOfWeek, [0]);
  });

  it('accepts @daily macro', () => {
    const parsed = parseCronExpression('@daily');
    assert.deepEqual(parsed.minutes, [0]);
    assert.deepEqual(parsed.hours, [0]);
  });

  it('rejects wrong field counts and out-of-range values', () => {
    assert.equal(validateCronExpression('* * *').valid, false);
    assert.equal(validateCronExpression('60 * * * *').valid, false);
    assert.equal(validateCronExpression('* 24 * * *').valid, false);
    assert.equal(validateCronExpression('*/0 * * * *').valid, false);
    assert.equal(validateCronExpression('').valid, false);
  });

  it('reports a normalized expression for valid input', () => {
    const result = validateCronExpression('  0  3 * * *  ');
    assert.equal(result.valid, true);
    assert.equal(result.normalized, '0 3 * * *');
  });
});

describe('cron matching and next-run computation', () => {
  it('matches an exact minute', () => {
    const parsed = parseCronExpression('30 4 * * *');
    assert.equal(matchesCron(parsed, localDate(2026, 3, 10, 4, 30)), true);
    assert.equal(matchesCron(parsed, localDate(2026, 3, 10, 4, 29)), false);
  });

  it('finds the next minute for */5', () => {
    const from = localDate(2026, 3, 10, 10, 7);
    const next = nextCronRun('*/5 * * * *', from);
    assert.notEqual(next, null);
    const nextDate = new Date(next!);
    assert.equal(nextDate.getHours(), 10);
    assert.equal(nextDate.getMinutes(), 10);
    assert.equal(nextDate.getSeconds(), 0);
  });

  it('rolls over to the next day for a fixed daily time', () => {
    const from = localDate(2026, 3, 10, 5, 0);
    const next = nextCronRun('0 3 * * *', from);
    assert.notEqual(next, null);
    const nextDate = new Date(next!);
    assert.equal(nextDate.getDate(), 11);
    assert.equal(nextDate.getHours(), 3);
    assert.equal(nextDate.getMinutes(), 0);
  });

  it('uses OR semantics when both dom and dow are restricted', () => {
    const parsed = parseCronExpression('0 0 1 * 1');
    // 2026-06-01 is a Monday and the 1st of the month -> both match
    assert.equal(matchesCron(parsed, localDate(2026, 6, 1, 0, 0)), true);
    // 2026-06-08 is a Monday but not the 1st -> dow match is enough
    assert.equal(matchesCron(parsed, localDate(2026, 6, 8, 0, 0)), true);
    // 2026-07-01 is a Wednesday and the 1st -> dom match is enough
    assert.equal(matchesCron(parsed, localDate(2026, 7, 1, 0, 0)), true);
    // 2026-06-03 is neither
    assert.equal(matchesCron(parsed, localDate(2026, 6, 3, 0, 0)), false);
  });

  it('returns null for an expression that can never fire', () => {
    assert.equal(nextCronRun('0 0 30 2 *', localDate(2026, 1, 1, 0, 0)), null);
  });

  it('accepts a numeric epoch timestamp as the starting point', () => {
    const from = localDate(2026, 3, 10, 10, 7);
    assert.equal(nextCronRun('*/5 * * * *', from.getTime()), nextCronRun('*/5 * * * *', from));
  });

  it('accepts an already-parsed expression', () => {
    const parsed = parseCronExpression('*/5 * * * *');
    assert.equal(nextCronRun(parsed, localDate(2026, 3, 10, 10, 7)), nextCronRun('*/5 * * * *', localDate(2026, 3, 10, 10, 7)));
  });
});

describe('cron expression error reporting', () => {
  it('rejects a non-numeric field value', () => {
    assert.throws(() => parseCronExpression('abc * * * *'), {
      message: 'Invalid minute value "abc"',
    });
  });

  it('rejects a month name mixed with an unknown token', () => {
    assert.throws(() => parseCronExpression('0 0 * janx *'), {
      message: 'Invalid month value "janx"',
    });
  });

  it('rejects out-of-range values with the field range in the message', () => {
    assert.throws(() => parseCronExpression('60 * * * *'), {
      message: 'minute value 60 out of range 0-59',
    });
    assert.throws(() => parseCronExpression('0 0 * 13 *'), {
      message: 'month value 13 out of range 1-12',
    });
  });

  it('rejects empty list entries', () => {
    assert.throws(() => parseCronExpression(', * * * *'), {
      message: 'Empty minute list entry in ","',
    });
    assert.throws(() => parseCronExpression('0 0 1 * ,2'), {
      message: 'Empty day-of-week list entry in ",2"',
    });
  });

  it('rejects a segment with more than one slash', () => {
    assert.throws(() => parseCronExpression('0/1/2 * * * *'), {
      message: 'Invalid minute segment "0/1/2"',
    });
  });

  it('rejects invalid steps', () => {
    assert.throws(() => parseCronExpression('*/0 * * * *'), {
      message: 'Invalid step "0" in minute field',
    });
    assert.throws(() => parseCronExpression('*/x * * * *'), {
      message: 'Invalid step "x" in minute field',
    });
  });

  it('rejects a range with more than one dash', () => {
    assert.throws(() => parseCronExpression('1-2-3 * * * *'), {
      message: 'Invalid minute range "1-2-3"',
    });
  });

  it('rejects a range whose start is after its end', () => {
    assert.throws(() => parseCronExpression('5-2 * * * *'), {
      message: 'Invalid minute range "5-2" (start after end)',
    });
  });

  it('surfaces the parse error message through validateCronExpression', () => {
    assert.deepEqual(validateCronExpression('5-2 * * * *'), {
      valid: false,
      error: 'Invalid minute range "5-2" (start after end)',
    });
    assert.deepEqual(validateCronExpression('0 0 * janx *'), {
      valid: false,
      error: 'Invalid month value "janx"',
    });
  });

  it('rejects a non-string expression at runtime', () => {
    assert.throws(() => parseCronExpression(123 as unknown as string), {
      message: 'Cron expression is required',
    });
  });
});

describe('cron field aliases', () => {
  it('treats ? as an alias for * on day-of-month and day-of-week', () => {
    const parsed = parseCronExpression('0 0 ? * ?');
    assert.deepEqual(parsed.daysOfMonth, Array.from({ length: 31 }, (_, i) => i + 1));
    assert.deepEqual(parsed.daysOfWeek, [0, 1, 2, 3, 4, 5, 6]);
    assert.equal(parsed.domRestricted, false);
    assert.equal(parsed.dowRestricted, false);
  });
});

describe('cron minute summary', () => {
  it('formats a raw expression with a list of minutes', () => {
    assert.equal(cronMinuteSummary('5,10,45 * * * *'), '05,10,45');
  });

  it('formats an already-parsed expression', () => {
    assert.equal(cronMinuteSummary(parseCronExpression('5,10,45 * * * *')), '05,10,45');
  });

  it('zero-pads a single minute', () => {
    assert.equal(cronMinuteSummary('0 * * * *'), '00');
  });

  it('lists every minute for *', () => {
    assert.equal(
      cronMinuteSummary('* * * * *'),
      '00,01,02,03,04,05,06,07,08,09,10,11,12,13,14,15,16,17,18,19,20,21,22,23,24,25,26,27,28,29,30,31,32,33,34,35,36,37,38,39,40,41,42,43,44,45,46,47,48,49,50,51,52,53,54,55,56,57,58,59'
    );
  });
});
