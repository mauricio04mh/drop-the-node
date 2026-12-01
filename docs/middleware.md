# Dependencias del middleware

Qué necesita el sistema para funcionar entre procesos, qué parte de eso resuelve hoy Ray y qué queda abierto para la versión nativa, sin Ray.

Cada fila parte de un requisito del sistema, no de una función de Ray. Las columnas son:

- **Requisito:** lo que el sistema necesita.
- **Mecanismo de Ray:** cómo lo resuelve hoy.
- **Supuesto:** lo que damos por cierto de Ray.
- **Evidencia:** la prueba que fija el supuesto (en `prototype/tests/`; sin archivo, `test_ray_runtime.py`), lo observado con el sistema en marcha o lo que solo dice la documentación de Ray. Lo que no tiene prueba se marca como **sin comprobar**.
- **Pregunta:** lo que tendrá que decidir la versión nativa.

Los enlaces a la documentación y al código de Ray son de la versión 2.58, la que usa el prototipo.

## Procesos e identidad

| Requisito | Mecanismo de Ray | Supuesto | Evidencia | Pregunta |
|---|---|---|---|---|
| Cada almacén y el agente de reparación corren en su propio proceso, separado del cliente. | Actores (`@ray.remote`): `raylet` arranca un proceso para cada uno. | Un actor vive en un proceso distinto del que lo llama. | `test_actor_runs_in_its_own_process`; observado con `ps`. | ¿Cómo se arranca cada almacén en su nodo y qué lo lanza? |
| Encontrar un almacén por su nombre lógico desde cualquier proceso (P1). | Actores con nombre (`store-1` … `store-5`, `repair`) en el *namespace* `dtn`, registrados en `gcs_server`; `ray.get_actor`. | Otro proceso conectado al clúster encuentra el actor por su nombre. | `test_named_actor_is_reachable_from_another_process`. | ¿Basta una lista fija `nombre → dirección`, si el conjunto de almacenes no cambia? ¿Cómo se entera un cliente de que un almacén cambió de dirección? |
| Los almacenes y el agente siguen vivos cuando termina la orden que los arrancó. | `lifetime="detached"`. | Un actor *detached* sobrevive a su creador; uno normal muere con él. | `test_detached_actor_outlives_the_driver_that_created_it`. | ¿Qué proceso es responsable de que cada almacén esté en marcha? |
| Arrancar el sistema dos veces no crea almacenes duplicados. | `get_if_exists=True` al crear cada actor. | Devuelve el actor que ya existe, con su memoria; sin la opción, repetir el nombre da `ValueError`. | `test_get_if_exists_returns_the_running_actor_instead_of_a_new_one`. | ¿Cómo se impide que dos procesos sirvan el mismo almacén sobre la misma carpeta? |
| Un almacén que cae vuelve solo y recupera sus datos. | `max_restarts=-1`: `gcs_server` reconstruye el actor y `raylet` arranca un proceso nuevo, que repite el constructor; el constructor reconstruye el índice desde el disco. | El actor reiniciado repite el constructor con los mismos argumentos, empieza con la memoria vacía y conserva su nombre. | `test_restarted_actor_runs_its_constructor_again_and_keeps_its_name`; `test_panel_ray.py::test_crashed_store_is_restarted_by_ray`. Observado: vuelve en unos 0,5 s, así que una caída entre dos lecturas no la nota ningún cliente. El papel de `gcs_server`: [«GCS Fault Tolerance»](https://docs.ray.io/en/releases-2.58.0/ray-core/fault_tolerance/gcs.html), y el constructor repetido, [«Actor Fault Tolerance»](https://docs.ray.io/en/releases-2.58.0/ray-core/fault_tolerance/actors.html), en la documentación de Ray. | ¿Quién relanza un proceso caído en su nodo y con qué configuración? |
| Que la caída de un solo proceso no deje a los clientes sin poder encontrar los almacenes, ni a los almacenes sin quien los relance. | No se cumple: un único `gcs_server`, en el nodo principal, guarda el registro de actores y decide los reinicios, y por defecto lo guarda en memoria. | Si `gcs_server` cae, cae el clúster de Ray entero. | Observado matando `gcs_server` con `kill -9` mientras sonaba una pista. Durante 60 s, la reproducción siguió sin cortes, porque las conexiones directas con los almacenes no pasan por él; pero un cliente nuevo no pudo conectarse: esperó unos 80 s y terminó con error. A los 60 s se cerraron solos todos los procesos de Ray: `raylet`, los cinco almacenes, el agente y también el proceso que reproducía, sin emitir ningún evento de fallo. Coincide con [«GCS Fault Tolerance»](https://docs.ray.io/en/releases-2.58.0/ray-core/fault_tolerance/gcs.html), en la documentación de Ray. | ¿Necesita la versión nativa algún proceso central? Si no lo hay, desaparece este punto único de fallo. |

## Llamadas entre procesos

| Requisito | Mecanismo de Ray | Supuesto | Evidencia | Pregunta |
|---|---|---|---|---|
| Llevar una petición y sus bytes a un almacén y traer la respuesta. | `.remote()`: la biblioteca de Ray de cada proceso serializa los argumentos y los envía por una conexión directa con el proceso del actor. | Cada cliente y el agente abren una conexión directa con cada almacén, sin intermediarios. | Observado con `ss`: una conexión por almacén y otra con `gcs_server`. | ¿Qué protocolo y qué formato de mensaje? ¿Cómo viajan los bytes de un objeto sin convertirlos? |
| Mover objetos grandes, como el audio original de una subida. | Los resultados y los argumentos de hasta 100 KiB viajan dentro del mensaje (los argumentos, hasta 10 MiB en total por llamada); los mayores pasan por el almacén de objetos compartido de la máquina y solo viaja una referencia. | Los segmentos (unos 32 KB), los manifiestos y las lápidas viajan dentro del mensaje; el original de una subida, por el almacén compartido. | `test_small_results_travel_in_the_reply_and_large_ones_through_the_object_store` para los resultados: el corte está entre 101 000 y 110 000 bytes, y el código de Ray lo fija en 100 KiB ([`ray_config_def.h`](https://github.com/ray-project/ray/blob/ray-2.58.0/src/ray/common/ray_config_def.h#L241-L245)). Para los argumentos, el código de Ray ([`_raylet.pyx`](https://github.com/ray-project/ray/blob/ray-2.58.0/python/ray/_raylet.pyx#L779-L826) y el límite de 10 MiB en [`ray_config_def.h`](https://github.com/ray-project/ray/blob/ray-2.58.0/src/ray/common/ray_config_def.h#L675)); sin prueba propia. | ¿Hace falta trocear las transferencias grandes o fijar un tamaño máximo de mensaje? |
| Pedir a varios almacenes a la vez y esperar la primera respuesta, con un plazo. | `ObjectRef` y `ray.wait(..., num_returns=1, timeout=...)`. | `.remote()` vuelve al instante; esperar con plazo no cancela lo pendiente; sin plazo, una espera puede no acabar nunca. | `test_remote_call_returns_before_the_work_finishes`, `test_wait_with_timeout_leaves_unfinished_calls_running`, `test_get_with_timeout_raises_when_the_actor_is_slow`. | ¿Cómo se representa una petición pendiente con su plazo? |
| Anular la petición que sobra cuando una lectura se duplica. | `ray.cancel` sobre un actor con hilos. | Una llamada que espera hilo no llega a ejecutarse; una ya en marcha termina igual y solo se descarta su resultado. En un actor de un solo hilo, cancelar no es fiable. | `test_cancel_prevents_a_queued_call_from_running_on_a_threaded_actor`, `test_cancel_does_not_interrupt_a_running_call_on_a_threaded_actor`, `test_cancelling_a_queued_call_on_a_single_threaded_actor_is_unreliable`. | ¿Cómo llega la cancelación al almacén y qué hace este con una lectura a medias? |
| Errores con significado entre procesos (P5): `NotFound`, `Unavailable`, `Corrupt`… | Ray serializa la excepción del actor y la vuelve a lanzar en el cliente. | Llegan su clase y sus campos, como `saturated` u `op_id`. | `test_application_error_reaches_the_driver_with_its_class_and_fields`. | ¿Cómo se codifica cada error en el protocolo? |

## Fallos y carga

| Requisito | Mecanismo de Ray | Supuesto | Evidencia | Pregunta |
|---|---|---|---|---|
| Enterarse de que un almacén cayó, en vez de esperar para siempre. | Las llamadas a un actor muerto fallan con `RayActorError` (`ActorDiedError`, `ActorUnavailableError`); `raylet` ve morir el proceso porque es su padre. | Una llamada en curso falla si el proceso del actor muere; llamar a un actor eliminado da `ActorDiedError`. | `test_call_in_flight_fails_when_the_actor_process_crashes`, `test_killed_actor_raises_actor_died_error`. | Sin Ray solo se ve una conexión rechazada, una conexión cortada o un plazo vencido: ¿bastan los plazos del detector para todas las caídas? |
| Enterarse de que un almacén se colgó: sigue vivo, pero no responde. | Ninguno: Ray no detecta un proceso colgado y las llamadas a él quedan esperando. | — | Observado congelando un almacén con `SIGSTOP`: Ray no reacciona. Lo descubren nuestros plazos y peticiones duplicadas: `test_playback_ray.py::test_a_hung_store_does_not_delay_the_start`, `test_repair.py::test_a_hung_store_leaves_out_only_itself`, `test_panel_ray.py::test_frozen_store_answers_nothing_until_resumed`. | Sin Ray, un almacén colgado y uno lento se ven igual: ¿debe pasar a sospechoso un almacén que siempre pierde contra su petición duplicada? |
| No repetir una llamada sin saber si es seguro repetirla. | `max_task_retries=0`: Ray no repite llamadas a actores. | Las llamadas en curso fallan aunque el actor vuelva, y la que se envía durante el reinicio también. | `test_calls_in_flight_fail_even_if_the_actor_restarts`. | ¿Qué operaciones del protocolo son idempotentes y quién decide repetir? |
| Un almacén atiende varias peticiones a la vez, con un límite, y rechaza las que no puede atender. | `max_concurrency` (actor con hilos), el doble del límite propio del almacén: los hilos de más solo atienden peticiones que el almacén rechaza por saturación. | Hasta K llamadas a la vez; la K+1 espera en cola, porque Ray no responde «ocupado». | `test_threaded_actor_runs_calls_concurrently`, `test_threaded_actor_queues_calls_beyond_its_limit`. | ¿Cómo se limita la concurrencia de un almacén y se rechaza al saturarse? |
| Provocar a voluntad los fallos del modelo de fallos (P8). | No es de Ray: la administración pide al actor su PID y le envía `kill -9` (caída) o `SIGSTOP` y `SIGCONT` (congelar y reanudar), o cambia un byte de su copia de un objeto en el disco. Ray trata el `kill -9` como una muerte inesperada y lo relanza. | Ray no distingue esa muerte de un fallo real. | `test_call_in_flight_fails_when_the_actor_process_crashes` y la prueba de reinicio, ambas con `SIGKILL`; `test_panel_ray.py::test_frozen_store_answers_nothing_until_resumed` y `test_panel_ray.py::test_damaged_copy_is_refused_by_its_store`. | ¿Cómo se provoca la caída o el aislamiento de un nodo entero, y la lentitud moderada, que hoy no se puede provocar? |

## Recursos y operación

| Requisito | Mecanismo de Ray | Supuesto | Evidencia | Pregunta |
|---|---|---|---|---|
| Los almacenes y el agente arrancan aunque las CPU que cuenta Ray estén ocupadas. | `num_cpus=0`. | Con todas las CPU reservadas, un actor por defecto o con `num_cpus=1` no arranca y uno con `num_cpus=0` sí. | `test_actor_without_cpus_starts_when_every_cpu_is_taken`. | ¿Hace falta algún reparto de recursos, si cada almacén tiene su propio nodo? |
| Cada almacén corre donde están sus datos. | El planificador de Ray elige el nodo de cada actor; con un solo nodo no hay elección. | Todo corre en una máquina, así que la carpeta de cada almacén siempre está a mano. | Observado: un solo nodo. | Con varios nodos, Ray no sabe dónde está el disco de cada almacén: ¿cómo se fija cada almacén a su nodo? |
| El código del sistema está disponible en los procesos de los actores. | Por sí solo, Ray añade a sus procesos únicamente la carpeta desde la que se lanzó el cliente ([`ray.init`](https://github.com/ray-project/ray/blob/ray-2.58.0/python/ray/_private/worker.py#L2658-L2694)), no el resto de su `sys.path` ni su `PYTHONPATH`. Por eso la administración, al conectarse, le pasa el paquete `dtn` (`runtime_env` con `py_modules`): Ray lo empaqueta, lo guarda en el clúster y lo instala en los procesos de los almacenes y del agente, también cuando se reinician. | Los actores ejecutan el código del cliente que los creó, se lance desde la carpeta que se lance. | `test_workers_import_code_from_the_driver_folder_not_its_sys_path` y `test_store_actor.py::test_stores_start_and_restart_when_launched_from_another_folder`. Observado: sin el paquete, lanzado desde otra carpeta, los almacenes mueren al crearse (`ModuleNotFoundError: No module named 'dtn'`); con él, arrancan y un almacén reiniciado vuelve en el mismo tiempo que antes. | ¿Cómo se despliega el ejecutable en cada nodo y cómo se comprueba que todos tienen la misma versión? |
| Registros para diagnosticar cada petición (P7). | Para los actores: Ray guarda su salida en los registros de su sesión, y los clientes no la reciben (`log_to_driver=False`). Los clientes no dependen de Ray: escriben en `DTN_LOG_FILE`. Cada línea lleva el `op_id`. | La salida de cada actor queda en los registros de la sesión de Ray. | Para los clientes, `test_cli.py::test_every_command_logs_its_operations_with_their_op_id`. Para los actores, observado: cada almacén y el agente escriben sus peticiones, con su `op_id`, en `/tmp/ray/session_latest/logs/worker-*.err`, como dice [«Configuring Logging»](https://docs.ray.io/en/releases-2.58.0/ray-observability/user-guides/configure-logging.html#logging-directory-structure) en la documentación de Ray. | ¿Dónde escribe sus registros cada almacén y cómo se reúnen por `op_id` los de todos los procesos? |

## Lo que Ray no pone

Esto es código nuestro y no depende de Ray. En la versión nativa cambia cómo llega cada llamada, no estas decisiones:

| Responsabilidad | Dónde está | Qué hace |
|---|---|---|
| Colocación de las réplicas | `dtn/placement.py` | Ordena los almacenes por *rendezvous hashing* sobre el identificador del objeto; cualquier proceso calcula el mismo orden. |
| Escritura replicada | `RayCluster.put`, `put_everywhere` | Escribe en los 3 primeros almacenes que responden, con un plazo según el tamaño; si uno falla, sigue con el siguiente. Las lápidas van a todos. |
| Detección de fallos | `dtn/detector.py` | Plazo adaptativo por almacén; el que no responde a tiempo pasa a sospechoso y se readmite cuando responde a una sonda. |
| Lectura con cambio de fuente | `RayCluster.get`, `get_traced` | Lee siguiendo el orden de colocación, duplica la petición si tarda y comprueba el hash de lo recibido. |
| Reproducción | `dtn/playback.py` | Ventana de 16 s, decodificación con ffmpeg, reloj propio que mide los cortes, reintentos con espera exponencial y nunca saltar un segmento. |
| Búsqueda repartida | `RayCluster.scatter`, `dtn/client.py` | Pregunta a todos los almacenes con plazo y une las respuestas; el resultado se marca completo si dejaron de responder menos de 3. |
| Reparación y limpieza | `dtn/repair.py`, `survey` en `dtn/store.py` | Pide a cada almacén su inventario en una sola petición, repone réplicas y borra lo que ninguna pista usa, con periodo de gracia. |
| Durabilidad e integridad | `dtn/store.py` | Un archivo por objeto, escrito con `fsync` antes de confirmar; SHA-256 al guardar, al leer y en segundo plano. |
| Idempotencia y orden de escritura | `dtn/client.py` | Los identificadores son el hash del contenido, así que repetir una subida es seguro; el manifiesto se escribe el último. |
| Misma configuración en todo el sistema | `dtn/config.py`, `RayCluster.connect`, `dtn/admin.py` | S y N se comprueban con `ping` al conectarse y quedan registrados en la carpeta de datos. |
| Panel web | `dtn/panel.py` | Servidor HTTP de la biblioteca estándar, solo para la propia máquina. Usa la biblioteca del cliente y `dtn.admin`, sin llamar a Ray directamente. |

## Lo que Ray ofrece y el sistema no usa

- **Tareas** y sus reintentos automáticos: todo el trabajo remoto va a actores con estado.
- **Almacén de objetos para resultados intermedios** y su reconstrucción repitiendo cálculos: los objetos viven en el disco de los almacenes.
- **Planificación por recursos** y grupos de colocación: cada almacén tiene un sitio fijo.
- **Autoescalado**, el *dashboard* y la conexión remota de clientes (Ray Client).

La versión nativa no necesita reconstruir nada de esto.
