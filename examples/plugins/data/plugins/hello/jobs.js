/**
 * Deletes the products without a name that are older than 30 days.
 *
 * @param {FsJobContext} context
 * @param {FsJob} job
 */
export const cleanUp = async (context, job) => {
  const before = new Date(job.scheduledAt.getTime() - 30 * 24 * 60 * 60 * 1000);
  const count = $db()
    .Builder('product')
    .Where({ name: { $null: true }, created_at: { $lt: before.toISOString() } })
    .Delete(context);

  $logger().Info(`${job.name}: ${count} products deleted`);
};
