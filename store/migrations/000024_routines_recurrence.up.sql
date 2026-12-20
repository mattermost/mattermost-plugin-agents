ALTER TABLE Agents_Routines
    ADD COLUMN IF NOT EXISTS Recurrence VARCHAR(32) NOT NULL DEFAULT 'weekly',
    ADD COLUMN IF NOT EXISTS RecurrenceInterval INT NOT NULL DEFAULT 1,
    ADD COLUMN IF NOT EXISTS MonthWeek INT NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS MonthDay INT NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS Month INT NOT NULL DEFAULT 0;

-- Keep one-shot rows aligned with the new recurrence field.
UPDATE Agents_Routines
SET Recurrence = 'once'
WHERE IsRecurring = FALSE AND Recurrence = 'weekly';

UPDATE Agents_Routines
SET Recurrence = 'weekdays'
WHERE IsRecurring = TRUE AND DaysOfWeek = 62 AND Recurrence = 'weekly';
